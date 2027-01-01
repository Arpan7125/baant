package peer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

// These tests use real connections on this computer and real files.

type world struct {
	*testing.T
	ctx     context.Context
	tracker string
}

func setup(t *testing.T) *world {
	server := httptest.NewServer(tracker.New().Handler())
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return &world{t, ctx, server.URL}
}

type student struct {
	*Node
	server *httptest.Server
	stop   func()
	sent   atomic.Int32
	mu     sync.Mutex
	events []Event
}

func (s *student) saw(kind string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// status remembers how a request was answered.
type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) { s.code = code; s.ResponseWriter.WriteHeader(code) }

// join starts a peer. wrap can change how it answers.
func (w *world) join(name, dir string, wrap func(http.Handler) http.Handler) *student {
	w.Helper()
	return w.joinAs(Config{Name: name, Dir: dir}, wrap)
}

func (w *world) joinAs(c Config, wrap func(http.Handler) http.Handler) *student {
	w.Helper()
	s := &student{}
	s.server = httptest.NewUnstartedServer(nil)
	c.Port, c.Poll = s.server.Listener.Addr().(*net.TCPAddr).Port, 30*time.Millisecond
	c.Tracker, c.HTTP = &tracker.Client{URL: w.tracker, HTTP: NewHTTP()}, NewHTTP()
	c.OnEvent = func(e Event) { s.mu.Lock(); s.events = append(s.events, e); s.mu.Unlock() }
	node, err := New(c)
	if err != nil {
		w.Fatal(err)
	}
	s.Node = node
	handler := node.Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	s.server.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		counted := &status{rw, http.StatusOK}
		handler.ServeHTTP(counted, r)
		if strings.Contains(r.URL.Path, "/pieces/") && counted.code == http.StatusOK {
			s.sent.Add(1)
		}
	})
	s.server.Start()
	ctx, cancel := context.WithCancel(w.ctx)
	finished := make(chan struct{})
	go func() { node.Run(ctx, 50*time.Millisecond, func(error) {}); close(finished) }()
	s.stop = sync.OnceFunc(func() { cancel(); <-finished; s.server.CloseClientConnections(); s.server.Close() })
	w.Cleanup(s.stop)
	return s
}

func random(n int) []byte {
	data := make([]byte, n)
	_, _ = io.ReadFull(rand.NewChaCha8([32]byte{7}), data)
	return data
}

func idOf(data []byte) pieces.Hash {
	list, _ := pieces.New(bytes.NewReader(data), int64(len(data)))
	return list.ID()
}

func (w *world) folder(files map[string][]byte) string {
	dir := w.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			w.Fatal(err)
		}
	}
	return dir
}

func (w *world) fetch(s *student, id pieces.Hash, name string, want []byte) string {
	w.Helper()
	path, err := s.Fetch(w.ctx, id, name)
	if err != nil {
		w.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		w.Fatalf("the file arrived wrong (%d of %d bytes): %v", len(got), len(want), err)
	}
	return path
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never happened: " + what)
}

func slow(d time.Duration) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/pieces/") {
				time.Sleep(d)
			}
			h.ServeHTTP(w, r)
		})
	}
}

func damage(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/pieces/") {
			h.ServeHTTP(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, r)
		data := recorder.Body.Bytes()
		if len(data) > 0 {
			data[len(data)/2] ^= 1
		}
		_, _ = w.Write(data)
	})
}

func TestStudentsSwapPieces(t *testing.T) {
	w := setup(t)
	data := random(30*pieces.MinSize + 5)
	seed := w.join("Asha", w.folder(map[string][]byte{"notes.bin": data}), slow(15*time.Millisecond))
	var wait sync.WaitGroup
	var others []*student
	for _, name := range []string{"Bilal", "Chitra", "Dev"} {
		s := w.join(name, t.TempDir(), slow(15*time.Millisecond))
		others = append(others, s)
		wait.Go(func() { w.fetch(s, idOf(data), "notes.bin", data) })
	}
	wait.Wait()
	swapped := int32(0)
	for _, s := range others {
		swapped += s.sent.Load()
	}
	if swapped == 0 {
		t.Error("everything came from the first student")
	}
	t.Logf("first student sent %d pieces, the others %d", seed.sent.Load(), swapped)
}

func TestDamagedPiecesAreRefused(t *testing.T) {
	w := setup(t)
	data := random(12 * pieces.MinSize)
	files := map[string][]byte{"a": data}
	w.join("Faulty", w.folder(files), damage)
	w.join("Honest", w.folder(files), slow(10*time.Millisecond))
	me := w.join("Me", t.TempDir(), nil)
	w.fetch(me, idOf(data), "a", data)
	if n := me.saw("damaged"); n < 1 || n > maxDamaged {
		t.Errorf("%d damaged pieces were taken", n)
	}
}

func TestOnlyDamagedPiecesNeverMakeAFile(t *testing.T) {
	w := setup(t)
	data := random(4 * pieces.MinSize)
	w.join("Faulty", w.folder(map[string][]byte{"a": data}), damage)
	me := w.join("Me", t.TempDir(), nil)
	ctx, cancel := context.WithTimeout(w.ctx, 500*time.Millisecond)
	defer cancel()
	if _, err := me.Fetch(ctx, idOf(data), "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	left, err := os.ReadDir(me.Dir)
	if err != nil || len(left) != 1 || left[0].Name() != hidden {
		t.Error(left, err)
	}
}

func TestTheOnlySourceLeavesAndComesBack(t *testing.T) {
	w := setup(t)
	data := random(20 * pieces.MinSize)
	dir := w.folder(map[string][]byte{"a": data})
	seed := w.join("Asha", dir, slow(20*time.Millisecond))
	me := w.join("Me", t.TempDir(), nil)
	done := make(chan struct{})
	go func() { w.fetch(me, idOf(data), "a", data); close(done) }()
	eventually(t, "a few pieces", func() bool { return me.saw("piece") > 3 })
	seed.stop()
	select {
	case <-done:
		t.Fatal("finished without a source")
	case <-time.After(200 * time.Millisecond):
	}
	w.join("Asha again", dir, nil)
	<-done
}

func TestAnInterruptedDownloadGoesOn(t *testing.T) {
	w := setup(t)
	data := random(20 * pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a": data}), slow(20*time.Millisecond))
	dir := t.TempDir()
	first := w.join("Me", dir, nil)
	ctx, cancel := context.WithCancel(w.ctx)
	go func() {
		eventually(t, "some pieces", func() bool { return first.saw("piece") > 5 })
		cancel()
	}()
	if _, err := first.Fetch(ctx, idOf(data), "a"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	got := first.saw("piece")
	first.stop()
	second := w.join("Me", dir, nil)
	if second.ID == first.ID {
		t.Error("two runs pass for one peer")
	}
	w.fetch(second, idOf(data), "a", data)
	if n := second.saw("piece"); n != 20-got {
		t.Errorf("fetched %d pieces again, had %d", n, got)
	}
}

func TestASilentPeerDoesNotHoldUpTheRest(t *testing.T) {
	w := setup(t)
	data := random(8 * pieces.MinSize)
	files := map[string][]byte{"a": data}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	w.join("Silent", w.folder(files), func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/pieces/") {
				select {
				case <-release:
				case <-r.Context().Done():
				}
				return
			}
			h.ServeHTTP(rw, r)
		})
	})
	w.join("Asha", w.folder(files), slow(5*time.Millisecond))
	started := time.Now()
	w.fetch(w.join("Me", t.TempDir(), nil), idOf(data), "a", data)
	if took := time.Since(started); took > 5*time.Second {
		t.Error("took", took)
	}
}

func TestNothingIsReplaced(t *testing.T) {
	w := setup(t)
	data := random(pieces.MinSize)
	w.join("Asha", w.folder(map[string][]byte{"a.txt": data}), nil)
	me := w.join("Me", w.folder(map[string][]byte{"a.txt": []byte("mine")}), nil)
	path := w.fetch(me, idOf(data), "a.txt", data)
	if filepath.Base(path) != "a (2).txt" {
		t.Error(path)
	}
	if mine, _ := os.ReadFile(filepath.Join(me.Dir, "a.txt")); string(mine) != "mine" {
		t.Error("my file was replaced")
	}
	if again := w.fetch(me, idOf(data), "a.txt", data); again != path {
		t.Error("fetched twice:", again)
	}
}

func TestScanFollowsTheFolder(t *testing.T) {
	w := setup(t)
	dir := w.folder(map[string][]byte{"a": []byte("one"), "copy": []byte("one"), "b": []byte("two"), "empty": {}, ".secret": []byte("x")})
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "deep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	node, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		if err := node.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		return len(node.Files())
	}
	if n := count(); n != 2 {
		t.Fatalf("%d files: %v", n, node.Files())
	}
	_ = os.Remove(filepath.Join(dir, "b"))
	if n := count(); n != 1 {
		t.Errorf("%d files after deleting one", n)
	}
	_ = os.Remove(filepath.Join(dir, "a"))
	if n := count(); n != 1 {
		t.Errorf("%d files, the copy is still there", n)
	}
}

func TestWhatPeersCanAskFor(t *testing.T) {
	data := random(2 * pieces.MinSize)
	dir := (&world{T: t}).folder(map[string][]byte{"a": data})
	node, _ := New(Config{Dir: dir})
	if err := node.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	ask := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		node.Handler().ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		return r
	}
	base := "/files/" + idOf(data).String()
	if r := ask(base + "/pieces/1"); r.Code != 200 || !bytes.Equal(r.Body.Bytes(), data[pieces.MinSize:]) {
		t.Error(r.Code)
	}
	for _, path := range []string{
		base + "/pieces/2", base + "/pieces/-1", base + "/pieces/x", base + "/pieces/" + strconv.Itoa(1<<62),
		"/files/" + pieces.Hash{}.String(), "/files/..%2F.baant%2Fkey", "/files/.baant/key", "/.baant/key", "/",
	} {
		if r := ask(path); r.Code == 200 {
			t.Errorf("%s was answered", path)
		}
	}
	// The file changes after the scan: the old pieces must not be sent any more.
	data[0] ^= 1
	_ = os.WriteFile(filepath.Join(dir, "a"), data, 0o600)
	if r := ask(base + "/pieces/0"); r.Code != 404 {
		t.Error("a changed piece was sent:", r.Code)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer other.Close()
	peer := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer peer.Close()
	node, _ := New(Config{Dir: t.TempDir(), HTTP: NewHTTP()})
	u, _ := url.Parse(peer.URL)
	if _, err := node.get(context.Background(), tracker.Peer{Address: u.Host}, "/files/x", 10, time.Second); err == nil || hit {
		t.Error("followed a redirect:", err)
	}
}

func TestSafeName(t *testing.T) {
	for name, want := range map[string]string{
		"notes.pdf":          "notes.pdf",
		"पाठ.txt":            "पाठ.txt",
		"../../etc/passwd":   "_.._etc_passwd",
		`..\..\start.bat`:    "_.._start.bat",
		`C:\x`:               "C__x",
		"/abs":               "_abs",
		".bashrc":            "bashrc",
		"..":                 "file",
		"":                   "file",
		"con.txt":            "_con.txt",
		"COM1":               "_COM1",
		"nul .txt":           "_nul .txt",
		"a.txt. ":            "a.txt",
		"a\x00\n.txt":        "a__.txt",
		"photo\u202Egpj.exe": "photo_gpj.exe",
		"stream.txt:evil":    "stream.txt_evil",
		"क्\u200dष.pdf":      "क्\u200dष.pdf",
	} {
		if got := SafeName(name); got != want {
			t.Errorf("%q became %q, not %q", name, got, want)
		}
	}
	long := SafeName(strings.Repeat("ल", 300) + ".pdf")
	if len(long) > 200 || !strings.HasSuffix(long, "ल.pdf") {
		t.Errorf("%d bytes: %s", len(long), long)
	}
}
