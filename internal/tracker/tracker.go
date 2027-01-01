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
	"net/netip"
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
	maxEntries = 100_000
	maxPast    = 50_000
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
	Key   string    `json:"-"` // from the signature header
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

// Found is the answer to a search. Total also counts the results that were left out.
type Found struct {
	Results []Result `json:"results"`
	Total   int      `json:"total"`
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
	// past holds the last time each peer that left had signed. Without it, a recording of it could bring it back.
	past map[string]time.Time
}

func New() *Tracker {
	return &Tracker{Now: time.Now, peers: map[string]*member{}, past: map[string]time.Time{}}
}

// Sign makes the body and signature of an announcement.
func Sign(key ed25519.PrivateKey, a Announcement) (body []byte, sig string, err error) {
	if body, err = json.Marshal(a); err != nil {
		return nil, "", err
	}
	return body, hex.EncodeToString(key.Public().(ed25519.PublicKey)) + ":" + hex.EncodeToString(ed25519.Sign(key, body)), nil
}

func open(body []byte, sig string) (a Announcement, err error) {
	// The signature comes first, so that only signed messages cost the work of reading them.
	public, rest, _ := strings.Cut(sig, ":")
	key, keyErr := hex.DecodeString(public)
	signed, sigErr := hex.DecodeString(rest)
	if keyErr != nil || sigErr != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, body, signed) {
		return a, errors.New("the signature is wrong")
	}
	if err = json.Unmarshal(body, &a); err != nil {
		return a, errors.New("the announcement could not be read")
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
			t.remove(key, m.Time)
		}
	}
	for key, signed := range t.past {
		if now.Sub(signed) > maxSkew { // too old to be accepted anyway
			delete(t.past, key)
		}
	}
}

func (t *Tracker) remove(key string, signed time.Time) {
	delete(t.peers, key)
	if len(t.past) < maxPast {
		t.past[key] = signed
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
	if last, left := t.past[a.Key]; old != nil && !a.Time.After(old.Time) || left && !a.Time.After(last) {
		return http.StatusConflict, errors.New("a newer announcement is already here")
	}
	if a.Leave {
		if old != nil {
			t.remove(a.Key, a.Time)
		}
		return http.StatusOK, nil
	}
	same, entries := 0, len(a.Files)
	for key, m := range t.peers {
		if key == a.Key {
			continue
		}
		entries += len(m.Files)
		if Computer(m.host) == Computer(host) {
			same++
		}
	}
	if old == nil || old.host != host || len(a.Files) > len(old.Files) {
		if same >= maxPerHost || entries > maxEntries || (old == nil && len(t.peers) >= maxPeers) {
			return http.StatusServiceUnavailable, errors.New("the tracker is full")
		}
	}
	delete(t.past, a.Key)
	t.peers[a.Key] = &member{Announcement: a, host: host, seen: now}
	return http.StatusOK, nil
}

// Computer is the part of an address that stands for one computer. One with IPv6 can choose among 2^64 addresses.
func Computer(host string) string {
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Unmap().Is4() {
		return host
	}
	network, _ := ip.WithZone("").Prefix(64)
	return network.String()
}

// Search finds files whose names hold every word. An empty search lists everything.
func (t *Tracker) Search(query string) Found {
	words := strings.Fields(strings.ToLower(query))
	return t.collect(func(name string) bool {
		name = strings.ToLower(name)
		for _, word := range words {
			if !strings.Contains(name, word) {
				return false
			}
		}
		return true
	}, nil)
}

// File finds one file by its ID.
func (t *Tracker) File(id pieces.Hash) (Result, bool) {
	if found := t.collect(func(string) bool { return true }, &id); found.Total == 1 {
		return found.Results[0], true
	}
	return Result{}, false
}

func (t *Tracker) collect(match func(name string) bool, only *pieces.Hash) Found {
	t.mu.Lock()
	t.sweep(t.Now())
	members := make([]*member, 0, len(t.peers)) // a listed member is never changed, only replaced
	for _, m := range t.peers {
		members = append(members, m)
	}
	t.mu.Unlock()
	found := map[pieces.Hash]*Result{}
	type label struct {
		name string
		size int64
	}
	names := map[pieces.Hash]map[label]int{}
	// Every computer counts once per file. Otherwise one with many identities could rename files or push its own up.
	type vote struct {
		host string
		id   pieces.Hash
	}
	voted := map[vote]bool{}
	sort.Slice(members, func(i, j int) bool { return members[i].Key < members[j].Key })
	for _, m := range members {
		for _, f := range m.Files {
			v := vote{Computer(m.host), f.ID}
			if only != nil && f.ID != *only || voted[v] {
				continue
			}
			voted[v] = true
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
			matches = matches || match(l.name)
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
	return Found{results[:min(len(results), maxResults)], len(results)}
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
	mux.HandleFunc("GET /files/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := pieces.ParseHash(r.PathValue("id"))
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		found := Found{Results: []Result{}}
		if result, ok := t.File(id); ok {
			found = Found{[]Result{result}, 1}
		}
		reply(w, found)
	})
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
