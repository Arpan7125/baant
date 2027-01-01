package tracker

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Arpan7125/baant/internal/pieces"
)

type bench struct {
	*testing.T
	tracker *Tracker
	now     time.Time
}

func setup(t *testing.T) *bench {
	b := &bench{T: t, tracker: New(), now: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)}
	b.tracker.Now = func() time.Time { return b.now }
	return b
}

func key(n byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, ed25519.SeedSize))
}

func (b *bench) post(host string, body []byte, sig string) int {
	r := httptest.NewRequest(http.MethodPost, "/announce", bytes.NewReader(body))
	r.RemoteAddr = host + ":5000"
	r.Header.Set(signature, sig)
	w := httptest.NewRecorder()
	b.tracker.Handler().ServeHTTP(w, r)
	return w.Code
}

func (b *bench) announce(n byte, host string, files ...Entry) int {
	b.Helper()
	b.now = b.now.Add(time.Second)
	body, sig, err := Sign(key(n), Announcement{Name: "P", Port: 7000, Time: b.now, Files: files})
	if err != nil {
		b.Fatal(err)
	}
	return b.post(host, body, sig)
}

func entry(id byte, name string, complete bool) Entry {
	return Entry{ID: pieces.Hash{id}, Name: name, Size: 10, Complete: complete}
}

func TestPeersAreListedWithTheAddressTheyCameFrom(t *testing.T) {
	b := setup(t)
	if code := b.announce(1, "10.0.0.1", entry(1, "notes.pdf", true)); code != 200 {
		t.Fatal(code)
	}
	b.announce(2, "10.0.0.2", entry(1, "notes.pdf", false))
	peers := b.tracker.Peers(pieces.Hash{1})
	if len(peers) != 2 {
		t.Fatal(peers)
	}
	for _, p := range peers {
		if p.Complete != (p.Address == "10.0.0.1:7000") {
			t.Error(p)
		}
	}
}

func TestPeersLeave(t *testing.T) {
	b := setup(t)
	b.announce(1, "10.0.0.1", entry(1, "a", true))
	b.announce(2, "10.0.0.2", entry(1, "a", true))
	body, sig, _ := Sign(key(1), Announcement{Time: b.now.Add(time.Second), Leave: true})
	b.post("10.0.0.1", body, sig)
	if n := len(b.tracker.Peers(pieces.Hash{1})); n != 1 {
		t.Fatalf("%d peers after one left", n)
	}
	b.now = b.now.Add(TTL + time.Second)
	if n := len(b.tracker.Search("")); n != 0 {
		t.Fatalf("%d files from silent peers", n)
	}
}

func TestNobodyCanSpeakForSomeoneElse(t *testing.T) {
	b := setup(t)
	b.announce(1, "10.0.0.1", entry(1, "a", true))
	mine := Announcement{Time: b.now.Add(time.Second), Leave: true}
	body, sig, _ := Sign(key(1), mine)
	_, other, _ := Sign(key(2), mine)
	tampered := bytes.Replace(body, []byte("true"), []byte("null"), 1)
	for name, code := range map[string]int{
		"signed by another": b.post("10.0.0.9", body, other),
		"no signature":      b.post("10.0.0.9", body, ""),
		"changed":           b.post("10.0.0.9", tampered, sig),
		"not json":          b.post("10.0.0.9", []byte("x"), sig),
	} {
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	// A recorded announcement must not work a second time.
	again, sig2, _ := Sign(key(1), Announcement{Name: "P", Port: 7000, Time: b.now})
	if code := b.post("10.0.0.9", again, sig2); code != http.StatusConflict {
		t.Errorf("replay: %d", code)
	}
	if p := b.tracker.Peers(pieces.Hash{1}); len(p) != 1 || p[0].Address != "10.0.0.1:7000" {
		t.Error(p)
	}
}

func TestBadAnnouncements(t *testing.T) {
	b := setup(t)
	good := Announcement{Name: "P", Port: 7000, Time: b.now, Files: []Entry{entry(1, "a", true)}}
	for name, change := range map[string]func(*Announcement){
		"old clock":      func(a *Announcement) { a.Time = b.now.Add(-time.Hour) },
		"future clock":   func(a *Announcement) { a.Time = b.now.Add(time.Hour) },
		"no name":        func(a *Announcement) { a.Name = "" },
		"escape in name": func(a *Announcement) { a.Name = "\x1b[2J" },
		"port":           func(a *Announcement) { a.Port = 70000 },
		"file name":      func(a *Announcement) { a.Files = []Entry{entry(1, "a\nb", true)} },
		"size":           func(a *Announcement) { a.Files = []Entry{{Name: "a", Size: -1}} },
		"many files":     func(a *Announcement) { a.Files = make([]Entry, MaxFiles+1) },
	} {
		a := good
		change(&a)
		body, sig, _ := Sign(key(1), a)
		if code := b.post("10.0.0.1", body, sig); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := b.post("10.0.0.1", bytes.Repeat([]byte(" "), maxBody+1), ""); code != http.StatusRequestEntityTooLarge {
		t.Error("too long:", code)
	}
}

func TestFullListFitsInAnAnnouncement(t *testing.T) {
	b := setup(t)
	files := make([]Entry, MaxFiles)
	for i := range files {
		files[i] = Entry{ID: pieces.Hash{byte(i), byte(i >> 8)}, Name: strings.Repeat("&", 255), Size: pieces.MaxFile}
	}
	if code := b.announce(1, "10.0.0.1", files...); code != 200 {
		t.Error(code)
	}
}

func TestOneAddressCannotFillTheTracker(t *testing.T) {
	b := setup(t)
	for i := range maxPerHost {
		if code := b.announce(byte(i+1), "10.0.0.1"); code != 200 {
			t.Fatal(i, code)
		}
	}
	if code := b.announce(200, "10.0.0.1"); code != http.StatusServiceUnavailable {
		t.Error(code)
	}
	if code := b.announce(1, "10.0.0.1"); code != 200 {
		t.Error("a listed peer was refused:", code)
	}
	if code := b.announce(200, "10.0.0.2"); code != 200 {
		t.Error("another address was refused:", code)
	}
}

func TestSearch(t *testing.T) {
	b := setup(t)
	b.announce(1, "10.0.0.1", entry(1, "Physics Notes.pdf", true), entry(2, "timetable.txt", true))
	b.announce(2, "10.0.0.2", entry(1, "Physics Notes.pdf", false))
	b.announce(3, "10.0.0.3", entry(1, "WRONG.pdf", true))
	for query, want := range map[string]int{"": 2, "notes physics": 1, "NOTES": 1, "notes chemistry": 0, "time": 1} {
		if got := b.tracker.Search(query); len(got) != want {
			t.Errorf("%q: %v", query, got)
		}
	}
	r := b.tracker.Search("physics")[0]
	if r.Name != "Physics Notes.pdf" || r.Complete != 2 || r.Partial != 1 || r.Size != 10 {
		t.Error(r)
	}
}
