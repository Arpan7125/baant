// Package demo runs a tracker and a few peers inside one program, so that visitors can watch them swap pieces.
// The peers and the tracker are the real ones. Only the network between them is simulated.
package demo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const trackerHost = "tracker"

var errOffline = errors.New("no connection")

// network carries requests between students without opening ports.
type network struct {
	tracker http.Handler
	mu      sync.Mutex
	hosts   map[string]*host // by address
}

type host struct {
	address string
	handler http.Handler
	delay   time.Duration // for sending one piece
	line    chan struct{} // one piece at a time leaves a student
	// Guarded by network.mu:
	online, faulty bool
	sent           int
}

func (n *network) online(h *host) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return h.online
}

// link is the network as one student sees it.
type link struct {
	*network
	self *host
}

func (l link) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	if !l.online(l.self) {
		return nil, errOffline
	}
	if r.URL.Host == trackerHost {
		return l.answer(r, l.tracker), nil
	}
	l.mu.Lock()
	to := l.hosts[r.URL.Host]
	l.mu.Unlock()
	if to == nil || !l.online(to) {
		return nil, errOffline
	}
	if !strings.Contains(r.URL.Path, "/pieces/") {
		return l.answer(r, to.handler), nil
	}
	select {
	case to.line <- struct{}{}:
		defer func() { <-to.line }()
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	if err := wait(r.Context(), to.delay); err != nil {
		return nil, err
	}
	response := l.answer(r, to.handler)
	l.mu.Lock()
	if !to.online || !l.self.online { // somebody left while the piece was on its way
		l.mu.Unlock()
		return nil, errOffline
	}
	faulty := to.faulty
	if response.StatusCode == http.StatusOK {
		to.sent++
	}
	l.mu.Unlock()
	if faulty {
		data, _ := io.ReadAll(response.Body)
		for i := range min(len(data), 64) {
			data[i] ^= 0xff
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
	}
	return response, nil
}

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (l link) answer(r *http.Request, handler http.Handler) *http.Response {
	request := r.Clone(r.Context())
	request.RemoteAddr = l.self.address
	if request.Body == nil {
		request.Body = http.NoBody
	}
	w := &recorder{header: http.Header{}, status: http.StatusOK}
	handler.ServeHTTP(w, request)
	return &http.Response{
		Status: http.StatusText(w.status), StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: io.NopCloser(&w.body), ContentLength: int64(w.body.Len()), Request: r,
	}
}

type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *recorder) Header() http.Header         { return w.header }
func (w *recorder) WriteHeader(status int)      { w.status = status }
func (w *recorder) Write(b []byte) (int, error) { return w.body.Write(b) }
