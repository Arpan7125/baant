// Package tracker keeps the list of who has which file. It never sees the files.
package tracker

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Arpan7125/baant/internal/pieces"
)

const (
	// TTL is how long a peer stays listed after its last announcement.
	TTL        = 90 * time.Second
	MaxFiles   = 500
	maxPeers   = 5000
	maxPerHost = 50 // people behind one router share an address
	maxBody    = 1 << 20
	maxSkew    = 10 * time.Minute
	maxResults = 100
	signature  = "X-Signature"
)

// Entry is one file a peer has, or is still fetching.
type Entry struct {
	ID       pieces.Hash `json:"id"`
	Name     string      `json:"name"`
	Size     int64       `json:"size"`
	Complete bool        `json:"complete"`
}

// Announcement is what a peer says about itself. It is signed, so nobody can change or remove another peer's entry.
type Announcement struct {
	Key   string    `json:"key"`
	Name  string    `json:"name"`
	Port  int       `json:"port"`
	Time  time.Time `json:"time"`
	Files []Entry   `json:"files"`
	Leave bool      `json:"leave,omitempty"`
}

// Peer is where to fetch a file.
type Peer struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	Complete bool   `json:"complete"`
}

// Result is one file in a search.
type Result struct {
	ID       pieces.Hash `json:"id"`
	Name     string      `json:"name"`
	Size     int64       `json:"size"`
	Complete int         `json:"complete"`
	Partial  int         `json:"partial"`
}

type member struct {
	Announcement
	host string
	seen time.Time
}

type Tracker struct {
	Now   func() time.Time
	mu    sync.Mutex
	peers map[string]*member
}

func New() *Tracker { return &Tracker{Now: time.Now, peers: map[string]*member{}} }

// Sign makes the body and signature of an announcement.
func Sign(key ed25519.PrivateKey, a Announcement) (body []byte, sig string, err error) {
	a.Key = hex.EncodeToString(key.Public().(ed25519.PublicKey))
	if body, err = json.Marshal(a); err != nil {
		return nil, "", err
	}
	return body, hex.EncodeToString(ed25519.Sign(key, body)), nil
}

func open(body []byte, sig string) (a Announcement, err error) {
	if err = json.Unmarshal(body, &a); err != nil {
		return a, errors.New("the announcement could not be read")
	}
	key, keyErr := hex.DecodeString(a.Key)
	signed, sigErr := hex.DecodeString(sig)
	if keyErr != nil || sigErr != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, body, signed) {
		return a, errors.New("the signature is wrong")
	}
	a.Key = hex.EncodeToString(key)
	return a, nil
}

func goodName(name string, longest int) bool {
	return name != "" && len(name) <= longest && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (a *Announcement) check(now time.Time) error {
	if skew := now.Sub(a.Time); skew > maxSkew || skew < -maxSkew {
		return errors.New("the clock of this computer is more than ten minutes off")
	}
	if a.Leave {
		return nil
	}
	if !goodName(a.Name, 60) {
		return errors.New("choose a name with up to 60 characters")
	}
	if a.Port < 1 || a.Port > 65535 {
		return errors.New("the port is not valid")
	}
	if len(a.Files) > MaxFiles {
		return errors.New("too many files: the limit is " + strconv.Itoa(MaxFiles))
	}
	for _, f := range a.Files {
		if !goodName(f.Name, 255) || f.Size < 1 || f.Size > pieces.MaxFile {
			return errors.New("one of the files has a name or size that cannot be listed")
		}
	}
	return nil
}

func (t *Tracker) sweep(now time.Time) {
	for key, m := range t.peers {
		if now.Sub(m.seen) > TTL {
			delete(t.peers, key)
		}
	}
}

func (t *Tracker) announce(a Announcement, host string) (int, error) {
	now := t.Now()
	if err := a.check(now); err != nil {
		return http.StatusBadRequest, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep(now)
	old := t.peers[a.Key]
	if old != nil && !a.Time.After(old.Time) {
		return http.StatusConflict, errors.New("a newer announcement is already here")
	}
	if a.Leave {
		delete(t.peers, a.Key)
		return http.StatusOK, nil
	}
	if old == nil || old.host != host {
		same := 0
		for _, m := range t.peers {
			if m.host == host {
				same++
			}
		}
		if same >= maxPerHost || (old == nil && len(t.peers) >= maxPeers) {
			return http.StatusServiceUnavailable, errors.New("the tracker is full")
		}
	}
	t.peers[a.Key] = &member{Announcement: a, host: host, seen: now}
	return http.StatusOK, nil
}

// Search finds files whose names hold every word. An empty search lists everything.
func (t *Tracker) Search(query string) []Result {
	words := strings.Fields(strings.ToLower(query))
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep(t.Now())
	found := map[pieces.Hash]*Result{}
	type label struct {
		name string
		size int64
	}
	names := map[pieces.Hash]map[label]int{}
	for _, m := range t.peers {
		for _, f := range m.Files {
			r := found[f.ID]
			if r == nil {
				r = &Result{ID: f.ID}
				found[f.ID], names[f.ID] = r, map[label]int{}
			}
			names[f.ID][label{f.Name, f.Size}]++
			if f.Complete {
				r.Complete++
			} else {
				r.Partial++
			}
		}
	}
	results := []Result{}
	for id, r := range found {
		matches := false
		for l, votes := range names[id] {
			lower, all := strings.ToLower(l.name), true
			for _, word := range words {
				all = all && strings.Contains(lower, word)
			}
			matches = matches || all
			// Peers can call the same file different things. The most common name wins.
			best := names[id][label{r.Name, r.Size}]
			if votes > best || (votes == best && (l.name < r.Name || (l.name == r.Name && l.size < r.Size))) {
				r.Name, r.Size = l.name, l.size
			}
		}
		if matches {
			results = append(results, *r)
		}
	}
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.Complete != b.Complete {
			return a.Complete > b.Complete
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID.String() < b.ID.String()
	})
	return results[:min(len(results), maxResults)]
}

// Peers lists who has a file or parts of it.
func (t *Tracker) Peers(id pieces.Hash) []Peer {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep(t.Now())
	peers := []Peer{}
	for _, m := range t.peers {
		for _, f := range m.Files {
			if f.ID == id {
				peers = append(peers, Peer{Key: m.Key, Name: m.Name, Address: net.JoinHostPort(m.host, strconv.Itoa(m.Port)), Complete: f.Complete})
				break
			}
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Key < peers[j].Key })
	return peers
}

func (t *Tracker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /announce", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			fail(w, http.StatusRequestEntityTooLarge, errors.New("the announcement is too long"))
			return
		}
		a, err := open(body, r.Header.Get(signature))
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		// The address is the one the request came from. A peer cannot send others to a computer that is not its own.
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		if status, err := t.announce(a, host); err != nil {
			fail(w, status, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) { reply(w, t.Search(r.URL.Query().Get("q"))) })
	mux.HandleFunc("GET /files/{id}/peers", func(w http.ResponseWriter, r *http.Request) {
		id, err := pieces.ParseHash(r.PathValue("id"))
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		reply(w, t.Peers(id))
	})
	return mux
}

func reply(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
