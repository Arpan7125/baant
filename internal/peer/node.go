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
	"maps"
	"net"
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

// hidden is the folder for unfinished downloads.
const hidden = ".baant"

// uploads is how many pieces are sent at the same time.
const uploads = 32

// uploadsEach is the limit for one address, so that one computer cannot keep the others waiting.
const uploadsEach = 4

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
	Poll time.Duration
	// Patience is how long a peer that sent damaged pieces is left alone, and the longest pause before asking one
	// again that did not answer. 0 means 60 polls and 30 seconds.
	Patience time.Duration
	// OnlyFetched leaves everything else in the folder alone: nothing but fetched files is shared.
	OnlyFetched bool
	OnEvent     func(Event)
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
	key     ed25519.PrivateKey
	ID      string
	scan    sync.Mutex // one scan at a time
	mu      sync.Mutex
	sending map[string]int // uploads by address
	files   map[pieces.Hash]*file
	known   map[string]*file // files in the folder by path, so that unchanged ones are not hashed again
	last    time.Time
	wanted  chan struct{}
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
	// A new key for every run: two programs on one folder, or on two copies of it, must not pass for one peer.
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Node{
		Config: c, key: key, ID: hex.EncodeToString(public),
		sending: map[string]int{}, files: map[pieces.Hash]*file{}, known: map[string]*file{}, wanted: make(chan struct{}, 1),
	}, nil
}

// Scan looks for new, changed and deleted files in the folder. Subfolders, links and hidden files are not shared.
// Every file is shared as soon as it is hashed. One that cannot be read is skipped and reported in the error.
func (n *Node) Scan(ctx context.Context) error {
	n.scan.Lock()
	defer n.scan.Unlock()
	entries, err := os.ReadDir(n.Dir)
	if err != nil {
		return err
	}
	n.mu.Lock()
	known := maps.Clone(n.known)
	n.mu.Unlock()
	gone := false
	for path, f := range known {
		if info, err := os.Lstat(path); err != nil || !f.matches(info) {
			n.mu.Lock()
			delete(n.known, path)
			n.index()
			n.mu.Unlock()
			delete(known, path)
			gone = true
		}
	}
	if gone {
		n.soon()
	}
	var problems []error
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || strings.HasPrefix(entry.Name(), ".") || isHidden(info) || info.Size() == 0 {
			continue
		}
		path := filepath.Join(n.Dir, entry.Name())
		if known[path] != nil {
			continue
		}
		list, err := hashFile(ctx, path, info.Size())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		f := &file{name: entry.Name(), path: path, list: list, have: make([]bool, len(list.Hashes)), modified: info.ModTime()}
		for i := range f.have {
			f.have[i] = true
		}
		n.mu.Lock()
		if n.known[path] == nil { // it may have been fetched into this place meanwhile
			n.known[path] = f
			n.index()
		}
		n.mu.Unlock()
		n.soon()
	}
	return errors.Join(problems...)
}

func (f *file) matches(info os.FileInfo) bool {
	return info.Mode().IsRegular() && f.list.Size == info.Size() && f.modified.Equal(info.ModTime())
}

// index rebuilds the list of files from the folder's content. n.mu must be held.
func (n *Node) index() {
	for id, f := range n.files {
		if !f.arriving {
			delete(n.files, id)
		}
	}
	for _, f := range n.known {
		if id := f.list.ID(); n.files[id] == nil {
			n.files[id] = f
		}
	}
}

// stoppable ends reading when the context ends.
type stoppable struct {
	io.Reader
	ctx context.Context
}

func (s stoppable) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.Reader.Read(p)
}

func hashFile(ctx context.Context, path string, size int64) (*pieces.List, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return pieces.New(stoppable{f, ctx}, size)
}

// Run keeps the tracker up to date until the context ends, and then says goodbye.
// Scanning runs beside it, because a big file takes longer to hash than the tracker waits for a sign of life.
func (n *Node) Run(ctx context.Context, every time.Duration, problem func(error)) {
	var scanning sync.WaitGroup
	defer scanning.Wait()
	if !n.OnlyFetched {
		scanning.Go(func() {
			for ctx.Err() == nil {
				if err := n.Scan(ctx); err != nil && ctx.Err() == nil {
					problem(err)
				}
				_ = sleep(ctx, every)
			}
		})
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := n.announce(ctx, false); err != nil && ctx.Err() == nil {
			problem(err)
		}
		_ = sleep(ctx, n.Poll/2) // many new files at once need only a few announcements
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
			a.Files = append(a.Files, tracker.Entry{ID: id, Name: SafeName(f.name), Size: f.list.Size, Complete: f.missing == 0})
		}
	}
	n.mu.Unlock()
	// If there are too many, the ones on their way matter most.
	sort.Slice(a.Files, func(i, j int) bool {
		if a.Files[i].Complete != a.Files[j].Complete {
			return !a.Files[i].Complete
		}
		return a.Files[i].Name < a.Files[j].Name
	})
	a.Files = a.Files[:min(len(a.Files), tracker.MaxFiles)]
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

func (n *Node) admit(host string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	all := 0
	for _, count := range n.sending {
		all += count
	}
	if all >= uploads || n.sending[host] >= uploadsEach {
		return false
	}
	n.sending[host]++
	return true
}

func (n *Node) release(host string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.sending[host]--; n.sending[host] == 0 {
		delete(n.sending, host)
	}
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
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !n.admit(host) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		defer n.release(host)
		// The other side waits no longer than this either. Not every writer has a deadline, and that is fine.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pieceTime))
		data, ok := n.piece(f, i)
		if !ok {
			http.NotFound(w, r)
			return
		}
		send(w, data)
	})
	return mux
}
