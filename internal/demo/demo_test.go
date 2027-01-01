package demo

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type visitor struct {
	*testing.T
	url string
}

func serve(t *testing.T, change func(*Config)) (*Server, visitor) {
	c := Defaults
	c.Speed = 10 * time.Millisecond
	if change != nil {
		change(&c)
	}
	s := NewServer(c)
	web := httptest.NewServer(s.Handler())
	t.Cleanup(func() { web.Close(); s.Close() })
	return s, visitor{t, web.URL}
}

func (v visitor) call(method, path, body string, header ...string) (int, []byte) {
	v.Helper()
	r, _ := http.NewRequest(method, v.url+path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		v.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func (v visitor) state(method, path, body string) (s state) {
	v.Helper()
	code, data := v.call(method, path, body)
	if code >= 300 {
		v.Fatalf("%s %s: %d %s", method, path, code, data)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		v.Fatal(err)
	}
	return s
}

func (v visitor) until(room, what string, ok func(state) bool) state {
	v.Helper()
	for range 1000 {
		if s := v.state("GET", "/api/rooms/"+room, ""); ok(s) {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	v.Fatal("never happened: " + what)
	return state{}
}

func TestEverybodyGetsTheFile(t *testing.T) {
	_, v := serve(t, nil)
	room := v.state("POST", "/api/rooms", "").Room
	if code, _ := v.call("GET", "/api/rooms/"+room+"/files/0", ""); code != 404 {
		t.Error("a file was given out before it was fetched:", code)
	}
	v.state("POST", "/api/rooms/"+room+"/files/0", "")
	s := v.until(room, "everybody is done", func(s state) bool {
		for _, one := range s.Students {
			if !one.Files[0].Done {
				return false
			}
		}
		return true
	})
	if strings.Trim(s.Students[1].Files[0].Have, "h") != "" {
		t.Error("the first owner fetched something:", s.Students[1].Files[0].Have)
	}
	if strings.Trim(s.Students[0].Files[0].Have, "12345") != "" {
		t.Error("pieces without a sender:", s.Students[0].Files[0].Have)
	}
	others := 0
	for _, one := range s.Students[2:] {
		others += one.Sent
	}
	if others == 0 {
		t.Error("only the first owner sent pieces")
	}
	code, data := v.call("GET", "/api/rooms/"+room+"/files/0", "")
	if code != 200 || !bytes.Equal(data, samples[0].data) {
		t.Error("the saved file is not the original:", code, len(data))
	}
}

func TestSwitches(t *testing.T) {
	_, v := serve(t, nil)
	room := v.state("POST", "/api/rooms", "").Room
	student := "/api/rooms/" + room + "/students/"
	v.state("PUT", student+"1", `{"online":true,"faulty":true}`)
	v.state("POST", "/api/rooms/"+room+"/files/0", "")
	s := v.until(room, "a damaged piece", func(s state) bool { return strings.Contains(strings.Join(s.Log, "\n"), "threw it away") })
	if strings.Trim(s.Students[0].Files[0].Have, ".") != "" {
		t.Error("a damaged piece was kept")
	}
	v.state("PUT", student+"1", `{"online":false,"faulty":false}`)
	time.Sleep(200 * time.Millisecond)
	if s = v.state("GET", "/api/rooms/"+room, ""); strings.Trim(s.Students[0].Files[0].Have, ".") != "" {
		t.Error("pieces came from somebody offline")
	}
	v.state("PUT", student+"1", `{"online":true,"faulty":false}`)
	v.until(room, "the file after all", func(s state) bool { return s.Students[0].Files[0].Done })
}

func TestRoomsArePrivateAndLimited(t *testing.T) {
	s, v := serve(t, func(c *Config) { c.Rooms, c.PerHost, c.ProxyHop, c.Away = 3, 2, 1, 100*time.Millisecond })
	open := func(from string) (int, state) {
		code, data := v.call("POST", "/api/rooms", "", "X-Forwarded-For", from)
		var got state
		_ = json.Unmarshal(data, &got)
		return code, got
	}
	_, first := open("198.51.100.1")
	_, second := open("198.51.100.1")
	dir := s.rooms[first.Room].dir
	if code, _ := open("198.51.100.1"); code != http.StatusTooManyRequests {
		t.Error("a room in use was replaced:", code)
	}
	time.Sleep(150 * time.Millisecond)
	v.call("GET", "/api/rooms/"+second.Room, "")
	// The left part of the header is made up by the visitor, so this is still the same address.
	if code, _ := open("203.0.113.9, 198.51.100.1"); code != 201 {
		t.Fatal(code)
	}
	if code, _ := v.call("GET", "/api/rooms/"+first.Room, ""); code != 404 {
		t.Error("the forgotten room is still there:", code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("its files are still there")
	}
	if code, _ := v.call("GET", "/api/rooms/"+second.Room, ""); code != 200 {
		t.Error("the newer room is gone:", code)
	}
	if code, _ := open("198.51.100.2"); code != 201 {
		t.Error(code)
	}
	if code, _ := open("198.51.100.3"); code != http.StatusServiceUnavailable {
		t.Error("more rooms than allowed:", code)
	}
}

func TestIdleRoomsAreRemoved(t *testing.T) {
	s, v := serve(t, func(c *Config) { c.Idle = 50 * time.Millisecond })
	room := v.state("POST", "/api/rooms", "").Room
	v.state("POST", "/api/rooms/"+room+"/files/0", "")
	s.Sweep()
	if len(s.rooms) != 1 {
		t.Fatal("a room in use was removed")
	}
	dir := s.rooms[room].dir
	time.Sleep(80 * time.Millisecond)
	s.Sweep()
	if _, err := os.Stat(dir); len(s.rooms) != 0 || !os.IsNotExist(err) {
		t.Error("the idle room is still there")
	}
}

func TestBadRequests(t *testing.T) {
	_, v := serve(t, nil)
	room := "/api/rooms/" + v.state("POST", "/api/rooms", "").Room
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/api/rooms/NOPE", "", 404},
		{"POST", room + "/files/3", "", 404},
		{"POST", room + "/files/-1", "", 404},
		{"GET", room + "/files/x", "", 404},
		{"PUT", room + "/students/6", `{"online":true,"faulty":true}`, 400},
		{"PUT", room + "/students/1", `{}`, 400},
		{"PUT", room + "/students/1", strings.Repeat(" ", 2000), 400},
		{"GET", "/app.js/../../../go.mod", "", 404},
		{"DELETE", room, "", 405},
		{"PUT", room + "/students/1", `{"online":1}`, 400},
	} {
		if code, _ := v.call(c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s: %d, not %d", c.method, c.path, code, c.want)
		}
	}
	r, err := http.Get(v.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error(r.StatusCode, r.Header)
	}
}

func TestStartOverGivesTheOldRoomBack(t *testing.T) {
	s, v := serve(t, func(c *Config) { c.Rooms = 1 })
	first := v.state("POST", "/api/rooms", "").Room
	if code, _ := v.call("POST", "/api/rooms", ""); code != http.StatusServiceUnavailable {
		t.Error("more rooms than allowed:", code)
	}
	second := v.state("POST", "/api/rooms?instead="+first, "").Room
	if code, _ := v.call("GET", "/api/rooms/"+first, ""); code != 404 || len(s.rooms) != 1 || s.rooms[second] == nil {
		t.Error("the old room is still there:", code)
	}
}

func TestOneVisitorCannotOpenRoomsWithoutEnd(t *testing.T) {
	_, v := serve(t, func(c *Config) { c.PerMinute, c.ProxyHop = 3, 1 })
	open := func(from, instead string) (int, state) {
		code, data := v.call("POST", "/api/rooms?instead="+instead, "", "X-Forwarded-For", from)
		var got state
		_ = json.Unmarshal(data, &got)
		return code, got
	}
	last := ""
	for i := range 3 {
		code, got := open("2001:db8::"+string(rune('1'+i)), last) // one IPv6 customer with changing addresses
		if code != 201 {
			t.Fatal(i, code)
		}
		last = got.Room
	}
	if code, _ := open("2001:db8::9", last); code != http.StatusTooManyRequests {
		t.Error(code)
	}
	if code, _ := v.call("GET", "/api/rooms/"+last, ""); code != 200 {
		t.Error("the refused visitor lost the old room:", code)
	}
	if code, _ := open("2001:db8:1::1", ""); code != 201 {
		t.Error("somebody else was refused:", code)
	}
}

func TestSwitchesDoNotUndoEachOther(t *testing.T) {
	_, v := serve(t, nil)
	student := "/api/rooms/" + v.state("POST", "/api/rooms", "").Room + "/students/"
	v.state("PUT", student+"1", `{"online":false}`)
	s := v.state("PUT", student+"1", `{"faulty":true}`)
	if s.Students[1].Online || !s.Students[1].Faulty {
		t.Error(s.Students[1])
	}
	v.state("PUT", student+"0", `{"online":false}`)
	if s = v.state("PUT", student+"0", `{"online":true}`); s.Log[len(s.Log)-1] != "You are back." {
		t.Error(s.Log)
	}
}

func TestStudentsAreTrustedAgainSoon(t *testing.T) {
	_, v := serve(t, func(c *Config) { c.Speed = 30 * time.Millisecond })
	room := "/api/rooms/" + v.state("POST", "/api/rooms", "").Room
	v.state("PUT", room+"/students/1", `{"faulty":true}`)
	v.state("POST", room+"/files/0", "")
	v.until(strings.TrimPrefix(room, "/api/rooms/"), "a ban", func(s state) bool { return strings.Contains(strings.Join(s.Log, "\n"), "will not ask Asha") })
	v.state("PUT", room+"/students/1", `{"faulty":false}`)
	good := time.Now()
	v.until(strings.TrimPrefix(room, "/api/rooms/"), "a piece", func(s state) bool { return strings.Trim(s.Students[0].Files[0].Have, ".") != "" })
	// 60 polls, the normal ban, would be 1.8 seconds.
	if took := time.Since(good); took > 1200*time.Millisecond {
		t.Error("took", took)
	}
}
