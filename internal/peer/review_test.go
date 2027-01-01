package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

func (w *world) listed(query string) []tracker.Result {
	w.Helper()
	found, err := (&tracker.Client{URL: w.tracker, HTTP: NewHTTP()}).Search(w.ctx, query)
	if err != nil {
		w.Fatal(err)
	}
	return found.Results
}

func TestFetchingSharesNothingElse(t *testing.T) {
	w := setup(t)
	data := random(6 * pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a": data}), nil)
	dir := w.folder(map[string][]byte{"passwords.txt": []byte("secret")})
	me := w.joinAs(Config{Name: "Me", Dir: dir, OnlyFetched: true}, nil)
	w.fetch(me, idOf(data), "a", data)
	eventually(t, "the fetched file is shared", func() bool { r := w.listed(""); return len(r) == 1 && r[0].Complete == 1 && len(me.Files()) == 1 })
	time.Sleep(200 * time.Millisecond) // several more announcements
	if r := w.listed("passwords"); len(r) != 0 {
		t.Error("a private file was listed:", r)
	}
}

func TestALongNameDoesNotStopTheOthers(t *testing.T) {
	w := setup(t)
	w.join("Asha", w.folder(map[string][]byte{"good": []byte("one"), strings.Repeat("ल", 80) + ".pdf": []byte("two")}), nil)
	eventually(t, "both files are listed", func() bool { return len(w.listed("")) == 2 })
}

func TestAFileThatIsThereIsNotFetchedAgain(t *testing.T) {
	w := setup(t)
	data := random(3 * pieces.MinSize)
	files := map[string][]byte{"a": data}
	w.join("Asha", w.folder(files), nil)
	me := w.joinAs(Config{Name: "Me", Dir: w.folder(files), OnlyFetched: true}, nil)
	path := w.fetch(me, idOf(data), "a", data)
	if me.saw("piece") != 0 || filepath.Base(path) != "a" {
		t.Error("fetched again as", path)
	}
	// Once it is deleted, it has to come from the others.
	other := w.joinAs(Config{Name: "Other", Dir: t.TempDir(), OnlyFetched: true}, nil)
	path = w.fetch(other, idOf(data), "a", data)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	w.fetch(other, idOf(data), "a", data)
}

func TestACompletePartFileIsEnough(t *testing.T) {
	w := setup(t)
	data := random(3 * pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a": data}), nil)
	me := w.join("Me", t.TempDir(), nil)
	if err := os.WriteFile(filepath.Join(me.Dir, hidden, idOf(data).String()+".part"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	w.fetch(me, idOf(data), "a", data)
	if me.saw("piece") != 0 {
		t.Error("fetched what was there")
	}
}

func TestTwoProgramsCannotFetchIntoOneFolder(t *testing.T) {
	w := setup(t)
	data := random(20 * pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a": data}), slow(20*time.Millisecond))
	dir := t.TempDir()
	first := w.joinAs(Config{Name: "One", Dir: dir, OnlyFetched: true}, nil)
	second := w.joinAs(Config{Name: "Two", Dir: dir, OnlyFetched: true}, nil)
	done := make(chan struct{})
	go func() { w.fetch(first, idOf(data), "a", data); close(done) }()
	eventually(t, "a piece", func() bool { return first.saw("piece") > 0 })
	if _, err := second.Fetch(w.ctx, idOf(data), "a"); err == nil || !strings.Contains(err.Error(), "another program") {
		t.Error(err)
	}
	<-done
}

func TestUselessPeersMakeRoom(t *testing.T) {
	w := setup(t)
	data := random(4 * pieces.MinSize)
	files := map[string][]byte{"a": data}
	var asked atomic.Int32
	nothing := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/have"):
				asked.Add(1)
				_, _ = rw.Write([]byte("0000"))
			default:
				h.ServeHTTP(rw, r)
			}
		})
	}
	// All tests run on one address, so more than maxPerHost of them fill every place.
	for i := range 12 {
		w.join(fmt.Sprint("Useless ", i), w.folder(files), nothing)
	}
	w.join("Asha", w.folder(files), nil)
	eventually(t, "everybody is listed", func() bool { r := w.listed(""); return len(r) == 1 && len(w.peers(idOf(data))) == 13 })
	w.fetch(w.join("Me", t.TempDir(), nil), idOf(data), "a", data)
}

func (w *world) peers(id pieces.Hash) []tracker.Peer {
	peers, _ := (&tracker.Client{URL: w.tracker, HTTP: NewHTTP()}).Peers(w.ctx, id)
	return peers
}

func TestARestartedTrackerDoesNotStopADownload(t *testing.T) {
	var current atomic.Pointer[http.Handler]
	first := tracker.New().Handler()
	current.Store(&first)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { (*current.Load()).ServeHTTP(rw, r) }))
	defer server.Close()
	w := setup(t)
	w.tracker = server.URL
	data := random(20 * pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a": data}), slow(20*time.Millisecond))
	me := w.join("Me", t.TempDir(), nil)
	done := make(chan struct{})
	go func() { w.fetch(me, idOf(data), "a", data); close(done) }()
	eventually(t, "a few pieces", func() bool { return me.saw("piece") > 2 })
	// The new tracker knows nobody and takes no announcements, so the seed is never listed again.
	empty := tracker.New().Handler()
	var restarted http.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			http.Error(rw, "{}", http.StatusServiceUnavailable)
			return
		}
		empty.ServeHTTP(rw, r)
	})
	current.Store(&restarted)
	<-done
}

func TestABusyPeerIsNotCalledUnreachable(t *testing.T) {
	w := setup(t)
	data := random(6 * pieces.MinSize)
	var n atomic.Int32
	w.join("Asha", w.folder(map[string][]byte{"a": data}), func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/pieces/") && n.Add(1)%3 != 0 {
				http.Error(rw, "busy", http.StatusServiceUnavailable)
				return
			}
			h.ServeHTTP(rw, r)
		})
	})
	me := w.join("Me", t.TempDir(), nil)
	w.fetch(me, idOf(data), "a", data)
	if me.saw("unreachable") != 0 {
		t.Error("a busy peer was reported as unreachable")
	}
}

func TestOneComputerCannotTakeEveryUpload(t *testing.T) {
	node, _ := New(Config{Dir: t.TempDir()})
	for i := range uploadsEach {
		if !node.admit("10.0.0.1") {
			t.Fatal(i)
		}
	}
	if node.admit("10.0.0.1") {
		t.Error("one address got more than its share")
	}
	if !node.admit("10.0.0.2") {
		t.Error("another address was refused")
	}
	node.release("10.0.0.1")
	if !node.admit("10.0.0.1") {
		t.Error("a free place was not given out")
	}
	for i := 3; node.admit(fmt.Sprint("10.0.1.", i)); i++ {
		if i > uploads+3 {
			t.Fatal("there is no limit")
		}
	}
}

func TestPiecesThatAreMissingAreNotSent(t *testing.T) {
	node, _ := New(Config{Dir: t.TempDir()})
	data := random(2 * pieces.MinSize)
	path := filepath.Join(node.Dir, "a")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := node.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	node.files[idOf(data)].have[0] = false
	for i, want := range []int{http.StatusNotFound, http.StatusOK} {
		r := httptest.NewRecorder()
		node.Handler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/files/%s/pieces/%d", idOf(data), i), nil))
		if r.Code != want {
			t.Errorf("piece %d: %d", i, r.Code)
		}
	}
}

func TestTheRarestPieceGoesFirst(t *testing.T) {
	d := &download{n: &Node{}, f: &file{have: make([]bool, 3)}, asked: map[int]time.Time{}, sources: map[string]*source{
		"a": {have: []bool{true, true, true}}, "b": {have: []bool{true, false, true}}, "c": {have: []bool{true, false, false}},
	}}
	for _, want := range []int{1, 2, 0} {
		if got := d.pick(d.sources["a"]); got != want {
			t.Errorf("piece %d, not %d", got, want)
		}
	}
}

func TestLongAnswersAreCut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := w.Write(make([]byte, 1<<16)); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	node, _ := New(Config{Dir: t.TempDir(), HTTP: NewHTTP()})
	data, err := node.get(t.Context(), tracker.Peer{Address: strings.TrimPrefix(server.URL, "http://")}, "/x", 1000, 5*time.Second)
	if err != nil || len(data) != 1001 {
		t.Error(len(data), err)
	}
}

func TestStoppingDoesNotWaitForABigFile(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	sparse(f)
	if err := errors.Join(f.Truncate(8<<30), f.Close()); err != nil {
		t.Skip(err)
	}
	node, _ := New(Config{Dir: dir})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := node.Scan(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Error("took", took)
	}
}
