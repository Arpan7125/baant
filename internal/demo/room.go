package demo

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Arpan7125/baant/internal/peer"
	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

var names = []string{"You", "Asha", "Bilal", "Chitra", "Dev", "Esha"}

const maxLog = 40

type student struct {
	node *peer.Node
	host *host
}

// room is one visitor's private group of students.
type room struct {
	id       string
	owner    string // address of the visitor
	dir      string
	net      *network
	students []*student
	ids      []pieces.Hash // of the samples
	ctx      context.Context
	cancel   context.CancelFunc
	running  sync.WaitGroup

	mu      sync.Mutex
	used    time.Time
	started map[int]bool
	log     []string
	logged  int
}

func newRoom(id, owner string, speed time.Duration) (*room, error) {
	dir, err := os.MkdirTemp("", "baant-demo-")
	if err != nil {
		return nil, err
	}
	r := &room{id: id, owner: owner, dir: dir, started: map[int]bool{}, used: time.Now()}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.net = &network{tracker: tracker.New().Handler(), hosts: map[string]*host{}}
	for _, s := range samples {
		r.ids = append(r.ids, s.id())
	}
	for i, name := range names {
		if err := r.join(i, name, speed); err != nil {
			r.close()
			return nil, err
		}
	}
	r.say("Six students joined. The tracker knows who has which file, but has no files itself.")
	return r, nil
}

func (s sample) id() pieces.Hash { return ids()[s.name] }

// ids is worked out once, because every visitor gets the same files.
var ids = sync.OnceValue(func() map[string]pieces.Hash {
	found := map[string]pieces.Hash{}
	for _, s := range samples {
		list, err := pieces.New(newReader(s.data), int64(len(s.data)))
		if err != nil {
			panic(err)
		}
		found[s.name] = list.ID()
	}
	return found
})

func (r *room) join(i int, name string, speed time.Duration) error {
	dir := filepath.Join(r.dir, fmt.Sprint(i))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, s := range samples {
		for _, owner := range s.owners {
			if owner == i {
				if err := os.WriteFile(filepath.Join(dir, s.name), s.data, 0o600); err != nil {
					return err
				}
			}
		}
	}
	// Everyone has a line of a different speed.
	h := &host{address: fmt.Sprintf("10.0.0.%d:7000", i+1), online: true, line: make(chan struct{}, 1), delay: speed * time.Duration(8+(i*5)%6) / 10}
	web := &http.Client{Transport: link{r.net, h}}
	node, err := peer.New(peer.Config{
		Name: name, Dir: dir, Port: 7000, HTTP: web, Poll: speed, Patience: 10 * speed,
		Tracker: &tracker.Client{URL: "http://" + trackerHost, HTTP: web},
		OnEvent: func(e peer.Event) { r.event(name, e) },
	})
	if err != nil {
		return err
	}
	h.handler = node.Handler()
	r.net.mu.Lock()
	r.net.hosts[h.address] = h
	r.net.mu.Unlock()
	r.students = append(r.students, &student{node, h})
	r.running.Go(func() { node.Run(r.ctx, 5*time.Second, func(error) {}) })
	return nil
}

func (r *room) fileName(id pieces.Hash) string {
	for i, known := range r.ids {
		if known == id {
			return samples[i].name
		}
	}
	return "a file"
}

func (r *room) event(who string, e peer.Event) {
	have := "has"
	if who == "You" {
		have = "have"
	}
	switch e.Kind {
	case "start":
		r.say(fmt.Sprintf("%s started fetching %s.", who, r.fileName(e.File)))
	case "damaged":
		r.say(fmt.Sprintf("%s got a damaged piece %d of %s from %s and threw it away.", who, e.Piece+1, r.fileName(e.File), e.From.Name))
	case "banned":
		r.say(fmt.Sprintf("%s will not ask %s for a few seconds.", who, e.From.Name))
	case "done":
		r.say(fmt.Sprintf("%s %s all of %s.", who, have, r.fileName(e.File)))
	}
}

func (r *room) say(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logged++
	r.log = append(r.log, line)
	if len(r.log) > maxLog {
		r.log = r.log[len(r.log)-maxLog:]
	}
}

// fetch makes the visitor fetch a file. The others want it too and join in a moment later.
func (r *room) fetch(file int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started[file] || r.ctx.Err() != nil {
		return
	}
	r.started[file] = true
	for i, s := range r.students {
		r.running.Go(func() {
			if wait(r.ctx, time.Duration(i)*400*time.Millisecond) != nil {
				return
			}
			for r.ctx.Err() == nil {
				if _, err := s.node.Fetch(r.ctx, r.ids[file], samples[file].name); err == nil {
					return
				}
				_ = wait(r.ctx, time.Second) // offline just now
			}
		})
	}
}

// set changes what is given and leaves the rest as it is.
func (r *room) set(i int, online, faulty *bool) {
	h := r.students[i].host
	r.net.mu.Lock()
	wasOnline, wasFaulty := h.online, h.faulty
	if online != nil {
		h.online = *online
	}
	if faulty != nil {
		h.faulty = *faulty
	}
	isOnline, isFaulty := h.online, h.faulty
	r.net.mu.Unlock()
	name, is := names[i], "is"
	if i == 0 {
		is = "are"
	}
	switch {
	case wasOnline && !isOnline:
		r.say(name + " lost the connection.")
	case !wasOnline && isOnline:
		r.say(name + " " + is + " back.")
	}
	switch {
	case !wasFaulty && isFaulty:
		r.say("From now on " + name + " sends damaged pieces.")
	case wasFaulty && !isFaulty:
		r.say(name + " sends good pieces again.")
	}
}

type fileState struct {
	Have string `json:"have"` // one character per piece: 0-5 is who sent it, "h" had it from the start, "." is missing
	Done bool   `json:"done"`
}

type studentState struct {
	Name   string      `json:"name"`
	Online bool        `json:"online"`
	Faulty bool        `json:"faulty"`
	Sent   int         `json:"sent"`
	Files  []fileState `json:"files"`
}

type sampleState struct {
	Name    string `json:"name"`
	About   string `json:"about"`
	Size    int    `json:"size"`
	Pieces  int    `json:"pieces"`
	Started bool   `json:"started"`
}

type state struct {
	Room     string         `json:"room"`
	Files    []sampleState  `json:"files"`
	Students []studentState `json:"students"`
	Log      []string       `json:"log"`
	Logged   int            `json:"logged"`
}

func (r *room) state() state {
	s := state{Room: r.id}
	r.mu.Lock()
	r.used = time.Now()
	s.Log = append([]string{}, r.log...)
	s.Logged = r.logged
	for i, f := range samples {
		s.Files = append(s.Files, sampleState{f.name, f.about, len(f.data), (len(f.data) + pieces.MinSize - 1) / pieces.MinSize, r.started[i]})
	}
	r.mu.Unlock()
	sender := map[string]byte{}
	for i, one := range r.students {
		sender[one.node.ID] = byte('0' + i)
	}
	for i, one := range r.students {
		r.net.mu.Lock()
		now := studentState{Name: names[i], Online: one.host.online, Faulty: one.host.faulty, Sent: one.host.sent}
		r.net.mu.Unlock()
		held := map[pieces.Hash]peer.Status{}
		for _, f := range one.node.Files() {
			held[f.ID] = f
		}
		for n, id := range r.ids {
			f := held[id]
			have := make([]byte, s.Files[n].Pieces)
			for p := range have {
				have[p] = '.'
				if p < len(f.Have) && f.Have[p] {
					have[p] = 'h'
					if p < len(f.From) {
						have[p] = sender[f.From[p]]
					}
				}
			}
			now.Files = append(now.Files, fileState{string(have), f.Done})
		}
		s.Students = append(s.Students, now)
	}
	return s
}

// finished returns the visitor's own copy of a file.
func (r *room) finished(file int) (string, bool) {
	for _, f := range r.students[0].node.Files() {
		if f.ID == r.ids[file] && f.Done {
			return f.Path, true
		}
	}
	return "", false
}

func (r *room) close() {
	r.mu.Lock() // fetch must not start anything once Wait is running
	r.cancel()
	r.mu.Unlock()
	r.running.Wait()
	_ = os.RemoveAll(r.dir)
}
