package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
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
	// maxPerHost keeps one computer with many identities from taking all the places.
	maxPerHost = 4
	// A peer that was of no use for this many polls makes room for another one, if somebody is waiting for the place.
	uselessPolls = 10
	pieceTime    = time.Minute
	// A peer that sent this many damaged pieces is left alone for a while.
	maxDamaged = 2
	banPolls   = 60
)

var (
	ErrFetching = errors.New("this file is already being fetched")
	errDamaged  = errors.New("the piece is damaged")
	errMissing  = errors.New("the peer does not have this")
	errBusy     = errors.New("the peer is busy")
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
	if response.StatusCode == http.StatusServiceUnavailable {
		return nil, errBusy
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(response.Status)
	}
	// One byte more than allowed is enough to see that an answer is too long.
	return io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
}

type source struct {
	peer    tracker.Peer
	have    []bool
	useful  time.Time // when it last gave us something
	failing bool
	cancel  context.CancelFunc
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
	if path, err := n.held(id); path != "" || err != nil {
		return path, err
	}
	list, err := n.findList(ctx, id)
	if err != nil {
		return "", err
	}
	if path := n.alreadyThere(ctx, id, list.Size, SafeName(name)); path != "" {
		return path, nil
	}
	lock, err := lockFile(filepath.Join(n.Dir, hidden, id.String()+".lock"))
	if err != nil {
		return "", fmt.Errorf("another program is fetching this file into the same folder: %w", err)
	}
	defer lock.Close() // the empty file stays: deleting it could let two programs in at once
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
		return n.held(id)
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

// held returns where a file is that the node already has.
func (n *Node) held(id pieces.Hash) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f := n.files[id]
	if f == nil {
		return "", nil
	}
	if f.arriving {
		return "", ErrFetching
	}
	if info, err := os.Lstat(f.path); err != nil || !f.matches(info) {
		delete(n.known, f.path)
		n.index()
		return "", nil
	}
	return f.path, nil
}

// alreadyThere looks for the file under the names it would be saved as. The folder may not have been scanned.
func (n *Node) alreadyThere(ctx context.Context, id pieces.Hash, size int64, name string) string {
	for i := 0; ; i++ {
		path := filepath.Join(n.Dir, numbered(name, i))
		info, err := os.Lstat(path)
		if err != nil {
			return ""
		}
		if !info.Mode().IsRegular() || info.Size() != size {
			continue
		}
		if list, err := hashFile(ctx, path, size); err == nil && list.ID() == id {
			return path
		}
	}
}

func (n *Node) findList(ctx context.Context, id pieces.Hash) (*pieces.List, error) {
	reached := false
	for {
		peers, err := n.Tracker.Peers(ctx, id)
		if err != nil && ctx.Err() == nil && !reached {
			return nil, err // probably a wrong address; later errors are worth waiting for
		}
		reached = true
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
	sparse(disk)
	if err := d.resume(ctx); err != nil {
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
func (d *download) resume(ctx context.Context) error {
	info, err := d.disk.Stat()
	if err != nil {
		return err
	}
	if info.Size() != d.f.list.Size {
		return d.disk.Truncate(d.f.list.Size)
	}
	buffer := make([]byte, d.f.list.PieceSize)
	for i := range d.f.have {
		if err := ctx.Err(); err != nil {
			return err
		}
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
		// A restarted tracker knows nobody for a while. That is no reason to let go of a peer that works.
		if address, known := listed[key]; address != s.peer.Address && (known || s.failing) {
			s.cancel()
			delete(d.sources, key)
		}
	}
	rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
	for _, peer := range peers {
		if peer.Key == d.n.ID || d.sources[peer.Key] != nil || time.Now().Before(d.banned[peer.Key]) || len(d.sources) >= maxSources || d.fromHost(peer) >= maxPerHost {
			continue
		}
		own, stop := context.WithCancel(ctx)
		s := &source{peer: peer, useful: time.Now(), cancel: stop}
		d.sources[peer.Key] = s
		d.workers.Go(func() { d.work(own, s) })
	}
}

// fromHost counts the sources on the same computer. d.mu must be held.
func (d *download) fromHost(peer tracker.Peer) (count int) {
	host, _, _ := net.SplitHostPort(peer.Address)
	for _, s := range d.sources {
		if other, _, _ := net.SplitHostPort(s.peer.Address); other == host {
			count++
		}
	}
	return count
}

// drop lets go of a peer and does not ask it again for some time.
func (d *download) drop(s *source, pause time.Duration) {
	d.banned[s.peer.Key] = time.Now().Add(pause)
	if d.sources[s.peer.Key] == s {
		delete(d.sources, s.peer.Key)
	}
}

// makeRoom gives up a peer that was of no use lately, but only if another one could take its place.
func (d *download) makeRoom(s *source) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Since(s.useful) < uselessPolls*d.n.Poll || (len(d.sources) < maxSources && d.fromHost(s.peer) < maxPerHost) {
		return false
	}
	d.drop(s, 2*uselessPolls*d.n.Poll)
	return true
}

// work asks one peer for one piece after the other.
func (d *download) work(ctx context.Context, s *source) {
	defer s.cancel()
	var checked time.Time
	failures, damaged := 0, 0
	for ctx.Err() == nil && !d.makeRoom(s) {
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
			d.mu.Lock()
			s.useful, s.failing = time.Now(), false
			d.mu.Unlock()
		case ctx.Err() != nil:
			return
		case errors.Is(err, errBusy):
			_ = sleep(ctx, d.n.Poll/4+rand.N(d.n.Poll/2))
		case errors.Is(err, errDamaged):
			d.n.OnEvent(Event{Kind: "damaged", File: d.id, Piece: piece, From: s.peer})
			if damaged++; damaged >= maxDamaged {
				d.mu.Lock()
				if d.n.Patience > 0 {
					d.drop(s, d.n.Patience)
				} else {
					d.drop(s, banPolls*d.n.Poll)
				}
				d.mu.Unlock()
				d.n.OnEvent(Event{Kind: "banned", File: d.id, From: s.peer})
				return
			}
		default:
			if failures == 0 {
				d.n.OnEvent(Event{Kind: "unreachable", File: d.id, Piece: piece, From: s.peer})
			}
			failures++
			d.mu.Lock()
			s.failing = true
			d.mu.Unlock()
			checked = time.Time{}
			longest := 30 * time.Second
			if d.n.Patience > 0 {
				longest = d.n.Patience
			}
			_ = sleep(ctx, min(d.n.Poll<<min(failures-1, 5), longest))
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
	data, err := d.n.get(ctx, s.peer, fmt.Sprintf("/files/%s/pieces/%d", d.id, i), size, pieceTime)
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
