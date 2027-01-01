package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

const (
	maxSources = 30
	// A peer that sent this many damaged pieces is left alone for a while.
	maxDamaged = 2
	banPolls   = 60
)

var (
	ErrFetching = errors.New("this file is already being fetched")
	errDamaged  = errors.New("the piece is damaged")
	errMissing  = errors.New("the peer does not have this")
)

func (n *Node) get(ctx context.Context, peer tracker.Peer, path string, limit int, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+peer.Address+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := n.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, errMissing
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(response.Status)
	}
	// One byte more than allowed is enough to see that an answer is too long.
	return io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
}

type source struct {
	peer   tracker.Peer
	have   []bool
	cancel context.CancelFunc
}

type download struct {
	n       *Node
	id      pieces.Hash
	f       *file
	disk    *os.File
	workers sync.WaitGroup
	done    chan struct{}
	failed  chan error

	mu      sync.Mutex
	sources map[string]*source
	asked   map[int]time.Time // pieces on their way, and since when
	banned  map[string]time.Time
}

// Fetch gets a file from everyone who has it or parts of it, and returns where it was saved.
// It waits while nobody is there, until the context ends. What has arrived is kept and used the next time.
func (n *Node) Fetch(ctx context.Context, id pieces.Hash, name string) (string, error) {
	n.mu.Lock()
	if f := n.files[id]; f != nil {
		defer n.mu.Unlock()
		if f.arriving {
			return "", ErrFetching
		}
		return f.path, nil
	}
	n.mu.Unlock()

	list, err := n.findList(ctx, id)
	if err != nil {
		return "", err
	}
	d := &download{
		n: n, id: id, done: make(chan struct{}), failed: make(chan error, 1),
		sources: map[string]*source{}, asked: map[int]time.Time{}, banned: map[string]time.Time{},
	}
	d.f = &file{
		name: SafeName(name), path: filepath.Join(n.Dir, hidden, id.String()+".part"), list: list,
		have: make([]bool, len(list.Hashes)), from: make([]string, len(list.Hashes)), missing: len(list.Hashes), arriving: true,
	}
	n.mu.Lock()
	if n.files[id] != nil {
		n.mu.Unlock()
		return "", ErrFetching
	}
	n.files[id] = d.f
	n.mu.Unlock()
	path, err := d.run(ctx)
	if err != nil {
		n.mu.Lock()
		delete(n.files, id)
		n.mu.Unlock()
	}
	n.soon()
	return path, err
}

func (n *Node) findList(ctx context.Context, id pieces.Hash) (*pieces.List, error) {
	for {
		peers, err := n.Tracker.Peers(ctx, id)
		if err != nil && ctx.Err() == nil {
			return nil, err
		}
		rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
		for _, peer := range peers[:min(len(peers), maxSources)] {
			if peer.Key == n.ID {
				continue
			}
			data, err := n.get(ctx, peer, "/files/"+id.String(), pieces.MaxList, 5*time.Second)
			if err != nil {
				continue
			}
			if list, err := pieces.Decode(id, data); err == nil {
				return list, nil
			}
		}
		if err := sleep(ctx, n.Poll); err != nil {
			return nil, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (d *download) run(ctx context.Context) (string, error) {
	n := d.n
	disk, err := os.OpenFile(d.f.path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", err
	}
	defer disk.Close() // closing twice is harmless
	d.disk = disk
	if err := d.resume(); err != nil {
		return "", err
	}
	n.OnEvent(Event{Kind: "start", File: d.id})
	n.soon()

	working, cancel := context.WithCancel(ctx)
	defer cancel()
	n.mu.Lock()
	complete := d.f.missing == 0
	n.mu.Unlock()
	for !complete {
		d.refresh(working)
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case err = <-d.failed:
		case <-d.done:
			complete = true
		case <-time.After(n.Poll):
		}
		if err != nil {
			break
		}
	}
	cancel()
	d.workers.Wait()
	if err != nil {
		return "", err
	}
	return d.finish()
}

// resume checks what an earlier, interrupted download left behind.
func (d *download) resume() error {
	info, err := d.disk.Stat()
	if err != nil {
		return err
	}
	if info.Size() != d.f.list.Size {
		return d.disk.Truncate(d.f.list.Size)
	}
	buffer := make([]byte, d.f.list.PieceSize)
	for i := range d.f.have {
		data := buffer[:d.f.list.Len(i)]
		if _, err := d.disk.ReadAt(data, d.f.list.Offset(i)); err != nil {
			return err
		}
		if d.f.list.Check(i, data) {
			d.n.mu.Lock()
			d.f.have[i] = true
			d.f.missing--
			d.n.mu.Unlock()
		}
	}
	return nil
}

// refresh asks the tracker for peers, starts on new ones and lets go of those that left.
func (d *download) refresh(ctx context.Context) {
	asking, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	peers, err := d.n.Tracker.Peers(asking, d.id)
	if err != nil {
		return // go on with the peers we know
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	listed := map[string]string{}
	for _, peer := range peers {
		listed[peer.Key] = peer.Address
	}
	for key, s := range d.sources {
		if listed[key] != s.peer.Address {
			s.cancel()
			delete(d.sources, key)
		}
	}
	rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
	for _, peer := range peers {
		if peer.Key == d.n.ID || d.sources[peer.Key] != nil || time.Now().Before(d.banned[peer.Key]) || len(d.sources) >= maxSources {
			continue
		}
		own, stop := context.WithCancel(ctx)
		s := &source{peer: peer, cancel: stop}
		d.sources[peer.Key] = s
		d.workers.Go(func() { d.work(own, s) })
	}
}

// work asks one peer for one piece after the other.
func (d *download) work(ctx context.Context, s *source) {
	defer s.cancel()
	var checked time.Time
	failures, damaged := 0, 0
	for ctx.Err() == nil {
		err := error(nil)
		if time.Since(checked) >= d.n.Poll {
			err = d.ask(ctx, s)
			checked = time.Now()
		}
		piece := -1
		if err == nil {
			if piece = d.pick(s); piece < 0 {
				_ = sleep(ctx, d.n.Poll/2)
				continue
			}
			err = d.fetch(ctx, s, piece)
		}
		switch {
		case err == nil:
			failures = 0
		case ctx.Err() != nil:
			return
		case errors.Is(err, errDamaged):
			d.n.OnEvent(Event{Kind: "damaged", File: d.id, Piece: piece, From: s.peer})
			if damaged++; damaged >= maxDamaged {
				d.mu.Lock()
				d.banned[s.peer.Key] = time.Now().Add(banPolls * d.n.Poll)
				if d.sources[s.peer.Key] == s {
					delete(d.sources, s.peer.Key)
				}
				d.mu.Unlock()
				return
			}
		default:
			if failures == 0 {
				d.n.OnEvent(Event{Kind: "unreachable", File: d.id, Piece: piece, From: s.peer})
			}
			failures++
			checked = time.Time{}
			_ = sleep(ctx, min(d.n.Poll<<min(failures-1, 5), 30*time.Second))
		}
	}
}

// ask finds out which pieces a peer has.
func (d *download) ask(ctx context.Context, s *source) error {
	count := len(d.f.have)
	data, err := d.n.get(ctx, s.peer, "/files/"+d.id.String()+"/have", count, 5*time.Second)
	if err == nil && len(data) != count {
		err = errors.New("the answer makes no sense")
	}
	have := make([]bool, count)
	if err == nil {
		for i, c := range data {
			have[i] = c == '1'
		}
	}
	d.mu.Lock()
	s.have = have
	d.mu.Unlock()
	return err
}

// pick chooses the piece that the fewest peers have, so that no piece is lost when somebody leaves.
// Once every piece is on its way, one that takes long is asked for a second time.
func (d *download) pick(s *source) int {
	d.n.mu.Lock()
	have := append([]bool(nil), d.f.have...)
	d.n.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	best, rarity, ties := -1, 0, 0
	late, lateSince := -1, time.Now().Add(-10*d.n.Poll)
	for i := range have {
		if have[i] || i >= len(s.have) || !s.have[i] {
			continue
		}
		if since, busy := d.asked[i]; busy {
			if since.Before(lateSince) {
				late, lateSince = i, since
			}
			continue
		}
		owners := 0
		for _, other := range d.sources {
			if i < len(other.have) && other.have[i] {
				owners++
			}
		}
		if best < 0 || owners < rarity {
			best, rarity, ties = i, owners, 0
		}
		// Chance decides between equals. Otherwise everybody fetches the same pieces and has nothing to swap.
		if owners == rarity {
			if ties++; rand.IntN(ties) == 0 {
				best = i
			}
		}
	}
	if best < 0 {
		best = late
	}
	if best >= 0 {
		d.asked[best] = time.Now()
	}
	return best
}

func (d *download) fetch(ctx context.Context, s *source, i int) error {
	defer func() {
		d.mu.Lock()
		delete(d.asked, i)
		d.mu.Unlock()
	}()
	size := d.f.list.Len(i)
	data, err := d.n.get(ctx, s.peer, fmt.Sprintf("/files/%s/pieces/%d", d.id, i), size, time.Minute)
	if err != nil {
		return err
	}
	if !d.f.list.Check(i, data) {
		return errDamaged
	}
	if _, err := d.disk.WriteAt(data, d.f.list.Offset(i)); err != nil {
		select {
		case d.failed <- fmt.Errorf("the piece could not be saved: %w", err):
		default:
		}
		return err
	}
	d.n.mu.Lock()
	first := !d.f.have[i]
	if first {
		d.f.have[i] = true
		d.f.from[i] = s.peer.Key
		d.f.missing--
	}
	last := first && d.f.missing == 0
	d.n.mu.Unlock()
	if first {
		d.n.OnEvent(Event{Kind: "piece", File: d.id, Piece: i, From: s.peer})
	}
	if last {
		close(d.done)
	}
	return nil
}

// finish moves the complete file into the folder, without replacing anything that is there.
func (d *download) finish() (string, error) {
	n := d.n
	n.scan.Lock()
	defer n.scan.Unlock()
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	if err := errors.Join(d.disk.Sync(), d.disk.Close()); err != nil {
		return "", err
	}
	var target string
	for i := 0; ; i++ {
		target = filepath.Join(n.Dir, numbered(d.f.name, i))
		reserved, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		reserved.Close()
		break
	}
	if err := os.Rename(d.f.path, target); err != nil {
		_ = os.Remove(target)
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	n.mu.Lock()
	d.f.path, d.f.name, d.f.modified = target, filepath.Base(target), info.ModTime()
	d.f.arriving = false
	n.known[target] = d.f
	n.mu.Unlock()
	n.OnEvent(Event{Kind: "done", File: d.id})
	return target, nil
}
