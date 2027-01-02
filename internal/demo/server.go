package demo

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Arpan7125/baant/internal/tracker"
)

//go:embed web
var web embed.FS

func newReader(data []byte) io.Reader { return bytes.NewReader(data) }

type Config struct {
	Speed   time.Duration // for one piece
	Idle    time.Duration // a room is removed after this long without its visitor
	Rooms   int
	PerHost int
	// PerMinute is how many rooms one address may open in a minute.
	PerMinute int
	Away      time.Duration // a room unused for this long may give way to a new one from the same address
	ProxyHop  int           // how many proxies in front of this server add to X-Forwarded-For
}

var Defaults = Config{Speed: 450 * time.Millisecond, Idle: 10 * time.Minute, Rooms: 15, PerHost: 6, PerMinute: 12, Away: 30 * time.Second}

type Server struct {
	Config
	mu     sync.Mutex
	rooms  map[string]*room
	making int
	busy   map[string]bool        // addresses whose room is being made
	opened map[string][]time.Time // when an address opened rooms lately
	closed bool
}

func NewServer(c Config) *Server {
	return &Server{Config: c, rooms: map[string]*room{}, busy: map[string]bool{}, opened: map[string][]time.Time{}}
}

// Sweep removes rooms that nobody looks at any more.
func (s *Server) Sweep() {
	s.mu.Lock()
	var old []*room
	for id, r := range s.rooms {
		r.mu.Lock()
		idle := time.Since(r.used) > s.Idle
		r.mu.Unlock()
		if idle {
			delete(s.rooms, id)
			old = append(old, r)
		}
	}
	for visitor, times := range s.opened {
		if time.Since(times[len(times)-1]) > time.Minute {
			delete(s.opened, visitor)
		}
	}
	s.mu.Unlock()
	for _, r := range old {
		r.close()
	}
}

func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	rooms := s.rooms
	s.rooms = map[string]*room{}
	s.mu.Unlock()
	for _, r := range rooms {
		r.close()
	}
}

// visitor is the address the nearest trusted proxy saw. Anything further left in the header can be made up.
func (s *Server) visitor(r *http.Request) string {
	if s.ProxyHop > 0 {
		chain := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if at := len(chain) - s.ProxyHop; at >= 0 {
			if ip := net.ParseIP(strings.TrimSpace(chain[at])); ip != nil {
				return tracker.Computer(ip.String())
			}
		}
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return tracker.Computer(host)
}

// open makes a room. It replaces the one with the ID old, if there is one.
func (s *Server) open(visitor, old string) (*room, int) {
	s.mu.Lock()
	var gone *room
	same := 0
	for _, r := range s.rooms {
		if r.owner == visitor {
			same++
			if s.PerHost > 0 && time.Since(r.lastUsed()) > s.Away && (gone == nil || r.lastUsed().Before(gone.lastUsed())) {
				gone = r
			}
		}
	}
	if r := s.rooms[old]; r != nil {
		gone = r
	} else if same < s.PerHost {
		gone = nil // there is a free place
	}
	now := time.Now()
	recent := slices.DeleteFunc(s.opened[visitor], func(t time.Time) bool { return now.Sub(t) > time.Minute })
	problem := 0
	switch {
	case s.closed || s.making >= 4 || gone == nil && len(s.rooms)+s.making >= s.Rooms:
		problem = http.StatusServiceUnavailable
	case gone == nil && same >= s.PerHost || s.busy[visitor] || len(recent) >= s.PerMinute:
		problem = http.StatusTooManyRequests
	}
	if problem != 0 {
		s.mu.Unlock()
		return nil, problem
	}
	if gone != nil {
		delete(s.rooms, gone.id)
	}
	s.opened[visitor] = append(recent, now)
	s.busy[visitor] = true
	s.making++
	s.mu.Unlock()
	if gone != nil {
		gone.close()
	}
	r, err := newRoom(rand.Text(), visitor, s.Speed)
	s.mu.Lock()
	s.making--
	delete(s.busy, visitor)
	closed := s.closed
	if err == nil && !closed {
		s.rooms[r.id] = r
	}
	s.mu.Unlock()
	if err != nil {
		return nil, http.StatusInternalServerError
	}
	if closed {
		r.close()
		return nil, http.StatusServiceUnavailable
	}
	return r, 0
}

func (r *room) lastUsed() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.used
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	files, err := fs.Sub(web, "web")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, map[string]bool{"ok": true}) })
	mux.HandleFunc("POST /api/rooms", func(w http.ResponseWriter, r *http.Request) {
		room, problem := s.open(s.visitor(r), r.URL.Query().Get("instead"))
		if problem != 0 {
			text := "The demo is full right now."
			if problem == http.StatusTooManyRequests {
				text = "There are too many groups from your network right now."
			}
			answer(w, problem, map[string]string{"error": text})
			return
		}
		answer(w, http.StatusCreated, room.state())
	})
	with := func(next func(http.ResponseWriter, *http.Request, *room)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			room := s.rooms[r.PathValue("room")]
			s.mu.Unlock()
			if room == nil {
				answer(w, http.StatusNotFound, map[string]string{"error": "This group has ended."})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1000)
			next(w, r, room)
		}
	}
	number := func(r *http.Request, name string, below int) (int, bool) {
		n, err := strconv.Atoi(r.PathValue(name))
		return n, err == nil && n >= 0 && n < below
	}
	mux.HandleFunc("GET /api/rooms/{room}", with(func(w http.ResponseWriter, _ *http.Request, room *room) { answer(w, http.StatusOK, room.state()) }))
	mux.HandleFunc("POST /api/rooms/{room}/files/{file}", with(func(w http.ResponseWriter, r *http.Request, room *room) {
		file, ok := number(r, "file", len(samples))
		if !ok {
			answer(w, http.StatusNotFound, map[string]string{"error": "There is no such file."})
			return
		}
		room.fetch(file)
		answer(w, http.StatusOK, room.state())
	}))
	mux.HandleFunc("GET /api/rooms/{room}/files/{file}", with(func(w http.ResponseWriter, r *http.Request, room *room) {
		file, ok := number(r, "file", len(samples))
		path := ""
		if ok {
			path, ok = room.finished(file)
		}
		if !ok {
			answer(w, http.StatusNotFound, map[string]string{"error": "You do not have all of this file yet."})
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+samples[file].name+`"`)
		http.ServeFile(w, r, path)
	}))
	mux.HandleFunc("PUT /api/rooms/{room}/students/{student}", with(func(w http.ResponseWriter, r *http.Request, room *room) {
		i, ok := number(r, "student", len(names))
		var body struct{ Online, Faulty *bool }
		if !ok || json.NewDecoder(r.Body).Decode(&body) != nil || body.Online == nil && body.Faulty == nil {
			answer(w, http.StatusBadRequest, map[string]string{"error": "This change was not understood."})
			return
		}
		room.set(i, body.Online, body.Faulty)
		answer(w, http.StatusOK, room.state())
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		mux.ServeHTTP(w, r)
	})
}

func answer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
