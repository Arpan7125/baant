// Package peer shares the files of one folder and fetches files from other peers.
package peer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

// hidden is the folder for the key and for unfinished downloads.
const hidden = ".baant"

// uploads is how many pieces are sent at the same time.
const uploads = 8

// Event tells what happened while fetching a file.
type Event struct {
	Kind  string // "start", "piece", "damaged", "unreachable", "done"
	File  pieces.Hash
	Piece int
	From  tracker.Peer
}

type Config struct {
	Name    string
	Dir     string
	Port    int
	Tracker *tracker.Client
	HTTP    *http.Client
	// Poll is how often a download looks for new peers and pieces.
	Poll    time.Duration
	OnEvent func(Event)
}

type file struct {
	mu       sync.RWMutex // held for reading while the file on disk is open, for writing while it moves
	name     string
	path     string
	list     *pieces.List
	have     []bool
	from     []string // key of the peer that sent each piece
	missing  int
	arriving bool // still being fetched, or not in its place yet
	modified time.Time
}

// NewHTTP makes the client for talking to other peers and the tracker.
func NewHTTP() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // peers are on the same network
	transport.MaxIdleConnsPerHost = 2
	return &http.Client{
		Transport:     transport,
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // a peer must not send us elsewhere
	}
}

type Node struct {
	Config
	key    ed25519.PrivateKey
	ID     string
	slots  chan struct{}
	scan   sync.Mutex // one scan or finished download at a time
	mu     sync.Mutex
	files  map[pieces.Hash]*file
	known  map[string]*file // files in the folder by path, so that unchanged ones are not hashed again
	last   time.Time
	wanted chan struct{}
}

func New(c Config) (*Node, error) {
	if c.Poll == 0 {
		c.Poll = 2 * time.Second
	}
	if c.OnEvent == nil {
		c.OnEvent = func(Event) {}
	}
	if err := os.MkdirAll(filepath.Join(c.Dir, hidden), 0o700); err != nil {
		return nil, err
	}
	key, err := loadKey(filepath.Join(c.Dir, hidden, "key"))
	if err != nil {
		return nil, err
	}
	return &Node{
		Config: c, key: key, ID: hex.EncodeToString(key.Public().(ed25519.PublicKey)),
		slots: make(chan struct{}, uploads), files: map[pieces.Hash]*file{}, known: map[string]*file{},
		wanted: make(chan struct{}, 1),
	}, nil
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	seed, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		seed = make([]byte, ed25519.SeedSize)
		_, _ = rand.Read(seed) // never fails
		err = os.WriteFile(path, seed, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is damaged: delete it to get a new identity", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Scan looks for new, changed and deleted files in the folder. Subfolders, links and hidden files are not shared.
// A file that cannot be read is skipped and reported in the error, the others are still shared.
func (n *Node) Scan() error {
	n.scan.Lock()
	defer n.scan.Unlock()
	entries, err := os.ReadDir(n.Dir)
	if err != nil {
		return err
	}
	var problems []error
	now := map[string]*file{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || strings.HasPrefix(entry.Name(), ".") || info.Size() == 0 {
			continue
		}
		path := filepath.Join(n.Dir, entry.Name())
		if old := n.known[path]; old != nil && old.list.Size == info.Size() && old.modified.Equal(info.ModTime()) {
			now[path] = old
			continue
		}
		list, err := hashFile(path, info.Size())
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		f := &file{name: entry.Name(), path: path, list: list, have: make([]bool, len(list.Hashes)), modified: info.ModTime()}
		for i := range f.have {
			f.have[i] = true
		}
		now[path] = f
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, f := range n.files {
		if !f.arriving {
			delete(n.files, id)
		}
	}
	for _, f := range now {
		if id := f.list.ID(); n.files[id] == nil {
			n.files[id] = f
		}
	}
	n.known = now
	return errors.Join(problems...)
}

func hashFile(path string, size int64) (*pieces.List, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return pieces.New(f, size)
}

// Run keeps the tracker up to date until the context ends, and then says goodbye.
func (n *Node) Run(ctx context.Context, every time.Duration, problem func(error)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := n.Scan(); err != nil {
			problem(err)
		}
		if err := n.announce(ctx, false); err != nil && ctx.Err() == nil {
			problem(err)
		}
		select {
		case <-ctx.Done():
			goodbye, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = n.announce(goodbye, true)
			return
		case <-ticker.C:
		case <-n.wanted:
		}
	}
}

func (n *Node) announce(ctx context.Context, leave bool) error {
	a := tracker.Announcement{Name: n.Name, Port: n.Port, Leave: leave}
	n.mu.Lock()
	a.Time = time.Now()
	if !a.Time.After(n.last) {
		a.Time = n.last.Add(time.Microsecond)
	}
	a.Time = a.Time.Round(0)
	n.last = a.Time
	if !leave {
		for id, f := range n.files {
			a.Files = append(a.Files, tracker.Entry{ID: id, Name: f.name, Size: f.list.Size, Complete: f.missing == 0})
		}
	}
	n.mu.Unlock()
	sort.Slice(a.Files, func(i, j int) bool { return a.Files[i].Name < a.Files[j].Name })
	if extra := len(a.Files) - tracker.MaxFiles; extra > 0 {
		a.Files = a.Files[:tracker.MaxFiles]
	}
	return n.Tracker.Announce(ctx, n.key, a)
}

// soon makes Run announce again without waiting for the next round.
func (n *Node) soon() {
	select {
	case n.wanted <- struct{}{}:
	default:
	}
}

// Status is a copy of what the node knows about one file.
type Status struct {
	ID   pieces.Hash
	Name string
	Path string
	Size int64
	Have []bool
	From []string
	Done bool
}

// Files lists what the node has or is fetching, by name.
func (n *Node) Files() []Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	all := make([]Status, 0, len(n.files))
	for id, f := range n.files {
		all = append(all, Status{
			ID: id, Name: f.name, Path: f.path, Size: f.list.Size, Done: !f.arriving,
			Have: append([]bool(nil), f.have...), From: append([]string(nil), f.from...),
		})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Name != all[j].Name {
			return all[i].Name < all[j].Name
		}
		return all[i].ID.String() < all[j].ID.String()
	})
	return all
}

func (n *Node) find(r *http.Request) (*file, bool) {
	id, err := pieces.ParseHash(r.PathValue("id"))
	n.mu.Lock()
	defer n.mu.Unlock()
	f := n.files[id]
	return f, err == nil && f != nil
}

// piece reads one piece. It is checked again, because the file may have changed since the last scan.
func (n *Node) piece(f *file, i int) ([]byte, bool) {
	n.mu.Lock()
	ok := i >= 0 && i < len(f.have) && f.have[i]
	n.mu.Unlock()
	if !ok {
		return nil, false
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	disk, err := os.Open(f.path)
	if err != nil {
		return nil, false
	}
	defer disk.Close()
	data := make([]byte, f.list.Len(i))
	if _, err := disk.ReadAt(data, f.list.Offset(i)); err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return data, f.list.Check(i, data)
}

// Handler is what other peers can ask for.
func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	send := func(w http.ResponseWriter, data []byte) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	}
	mux.HandleFunc("GET /files/{id}", func(w http.ResponseWriter, r *http.Request) {
		f, ok := n.find(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		send(w, f.list.Encode())
	})
	mux.HandleFunc("GET /files/{id}/have", func(w http.ResponseWriter, r *http.Request) {
		f, ok := n.find(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		n.mu.Lock()
		have := make([]byte, len(f.have))
		for i, yes := range f.have {
			have[i] = '0'
			if yes {
				have[i] = '1'
			}
		}
		n.mu.Unlock()
		send(w, have)
	})
	mux.HandleFunc("GET /files/{id}/pieces/{piece}", func(w http.ResponseWriter, r *http.Request) {
		f, ok := n.find(r)
		i, err := strconv.Atoi(r.PathValue("piece"))
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		select {
		case n.slots <- struct{}{}:
			defer func() { <-n.slots }()
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		data, ok := n.piece(f, i)
		if !ok {
			http.NotFound(w, r)
			return
		}
		send(w, data)
	})
	return mux
}
