// Baant shares files between computers on the same network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Arpan7125/baant/internal/peer"
	"github.com/Arpan7125/baant/internal/pieces"
	"github.com/Arpan7125/baant/internal/tracker"
)

const usage = `Baant shares files between computers on the same network.

  baant tracker                                   keep the list of who has what (one computer does this)
  baant share  -tracker http://ADDRESS:7070       share the files in this folder
  baant search -tracker http://ADDRESS:7070 WORDS find files
  baant get    -tracker http://ADDRESS:7070 ID    fetch a file, and share only that file while fetching

Add -h to a command to see its options.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second Ctrl+C ends the program at once
	var err error
	switch args := os.Args[2:]; os.Args[1] {
	case "tracker":
		err = runTracker(ctx, args)
	case "share":
		err = runShare(ctx, args)
	case "search":
		err = runSearch(ctx, args)
	case "get":
		err = runGet(ctx, args)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("there is no command %q; try: baant help", os.Args[1])
	}
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "\nStopped. Nothing is lost: the same command goes on from here.")
		os.Exit(130)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "baant:", err)
		os.Exit(1)
	}
}

// serve answers on the listener until the context ends.
func serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		server.Close()
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runTracker(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("tracker", flag.ExitOnError)
	address := flags.String("listen", ":7070", "address and port to listen on")
	_ = flags.Parse(args)
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	at := listener.Addr().(*net.TCPAddr)
	others := addresses()
	if !at.IP.IsUnspecified() {
		others = []string{at.IP.String()}
	}
	if at.IP.IsLoopback() || len(others) == 0 {
		fmt.Printf("The tracker is running, for programs on this computer only:\n  -tracker http://%s\n", net.JoinHostPort("127.0.0.1", fmt.Sprint(at.Port)))
		return serve(ctx, listener, tracker.New().Handler())
	}
	fmt.Println("The tracker is running. Everyone on this network can use:")
	for _, ip := range others {
		fmt.Printf("  -tracker http://%s\n", net.JoinHostPort(ip, fmt.Sprint(at.Port)))
	}
	return serve(ctx, listener, tracker.New().Handler())
}

func addresses() (found []string) {
	all, _ := net.InterfaceAddrs()
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			found = append(found, n.IP.String())
		}
	}
	return found
}

func client(address string) (*tracker.Client, error) {
	if address == "" {
		return nil, errors.New("say where the tracker is, for example: -tracker http://192.168.1.10:7070")
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%q is not a tracker address; it looks like http://192.168.1.10:7070", address)
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
		fmt.Fprintln(os.Stderr, "Note: with this tracker address only programs on this computer can fetch from you. Use the computer's network address to share with others.")
	}
	web := peer.NewHTTP()
	web.Timeout = 15 * time.Second
	return &tracker.Client{URL: address, HTTP: web}, nil
}

// start opens the port and keeps the node running. The returned function says goodbye to the tracker and waits for it.
// check looks at the arguments before anything is written to the folder.
func start(ctx context.Context, flags *flag.FlagSet, args []string, onlyFetched bool, onEvent func(peer.Event), check func() error) (*peer.Node, func(), error) {
	address := flags.String("tracker", os.Getenv("BAANT_TRACKER"), "address of the tracker, or set BAANT_TRACKER")
	folder := flags.String("dir", ".", "folder to share and to save files in")
	listen := flags.String("listen", ":0", "address and port for other peers; 0 picks a free port")
	host, _ := os.Hostname()
	name := flags.String("name", host, "the name others see")
	_ = flags.Parse(args)
	if err := check(); err != nil {
		return nil, nil, err
	}
	trackerClient, err := client(*address)
	if err != nil {
		return nil, nil, err
	}
	for len(*name) > 60 { // the tracker takes no longer ones
		r := []rune(*name)
		*name = string(r[:len(r)-1])
	}
	if info, err := os.Stat(*folder); err != nil || !info.IsDir() {
		return nil, nil, fmt.Errorf("there is no folder %q", *folder)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return nil, nil, err
	}
	node, err := peer.New(peer.Config{
		Name: *name, Dir: *folder, Port: listener.Addr().(*net.TCPAddr).Port,
		Tracker: trackerClient, HTTP: peer.NewHTTP(), OnEvent: onEvent, OnlyFetched: onlyFetched,
	})
	if err != nil {
		listener.Close()
		return nil, nil, err
	}
	running, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		if err := serve(running, listener, node.Handler()); err != nil {
			fmt.Fprintln(os.Stderr, "baant:", err)
		}
	}()
	go func() {
		defer close(stopped)
		node.Run(running, 30*time.Second, func(err error) { fmt.Fprintln(os.Stderr, "baant:", err) })
	}()
	return node, func() { cancel(); <-stopped }, nil
}

func runShare(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("share", flag.ExitOnError)
	node, stop, err := start(ctx, flags, args, false, nil, func() error {
		if flags.NArg() > 0 {
			return fmt.Errorf("share does not know what to do with %q; use -dir to choose a folder", flags.Arg(0))
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer stop()
	folder, err := filepath.Abs(node.Dir)
	if err != nil {
		return err
	}
	fmt.Printf("Sharing %s as %s. Everyone who can reach the tracker can fetch these files. Press Ctrl+C to stop.\n", folder, node.Name)
	shown := map[pieces.Hash]bool{}
	for {
		for _, f := range node.Files() {
			if !shown[f.ID] {
				shown[f.ID] = true
				if len(shown) == tracker.MaxFiles+1 {
					fmt.Printf("There are more than %d files. Only the first %d by name are shared.\n", tracker.MaxFiles, tracker.MaxFiles)
				}
				if len(shown) > tracker.MaxFiles {
					continue
				}
				fmt.Printf("  %s  %s  %s\n", f.ID, size(f.Size), f.Name)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func runSearch(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("search", flag.ExitOnError)
	address := flags.String("tracker", os.Getenv("BAANT_TRACKER"), "address of the tracker, or set BAANT_TRACKER")
	_ = flags.Parse(args)
	for _, word := range flags.Args() {
		if strings.HasPrefix(word, "-") {
			return fmt.Errorf("put %s before the words to search for", word)
		}
	}
	c, err := client(*address)
	if err != nil {
		return err
	}
	found, err := c.Search(ctx, strings.Join(flags.Args(), " "))
	if err != nil {
		return err
	}
	results := found.Results
	if len(results) == 0 {
		fmt.Println("Nobody is sharing a file like that right now.")
	}
	for _, r := range results {
		fmt.Printf("%s  %s  %s  (%d complete, %d partly)\n", r.ID, size(r.Size), plain(r.Name), r.Complete, r.Partial)
	}
	if more := found.Total - len(results); more > 0 {
		fmt.Printf("%d more are not shown. Add a word to narrow it down.\n", more)
	}
	return nil
}

func runGet(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("get", flag.ExitOnError)
	stay := flags.Bool("stay", false, "keep sharing after the file has arrived")
	var id pieces.Hash
	node, stop, err := start(ctx, flags, args, true, func(e peer.Event) {
		switch e.Kind {
		case "damaged":
			fmt.Printf("\n%s sent a damaged piece. It was thrown away.\n", plain(e.From.Name))
		case "unreachable":
			fmt.Printf("\n%s cannot be reached right now.\n", plain(e.From.Name))
		}
	}, func() (err error) {
		if flags.NArg() != 1 {
			return errors.New("give one file ID, as search shows it; options go before it")
		}
		id, err = pieces.ParseHash(flags.Arg(0))
		return err
	})
	if err != nil {
		return err
	}
	defer stop()
	name := id.String()[:12]
	known, err := node.Tracker.File(ctx, id)
	if err != nil {
		return err
	}
	if known != nil {
		name = known.Name
		fmt.Printf("Fetching %s. While it arrives, others can fetch it from you. Nothing else in the folder is shared.\n", plain(name))
	} else {
		fmt.Println("Nobody is sharing this file right now. Waiting for someone. Press Ctrl+C to stop.")
	}
	type result struct {
		path string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		path, err := node.Fetch(ctx, id, name)
		done <- result{path, err}
	}()
	for {
		select {
		case r := <-done:
			if r.err != nil {
				return r.err
			}
			fmt.Printf("\nSaved as %s. Every piece was checked.\n", r.path)
			if *stay {
				fmt.Println("Still sharing. Press Ctrl+C to stop.")
				<-ctx.Done()
			}
			return nil
		case <-time.After(300 * time.Millisecond):
			for _, f := range node.Files() {
				if f.ID == id && !f.Done {
					have := 0
					for _, yes := range f.Have {
						if yes {
							have++
						}
					}
					fmt.Printf("\r%d of %d pieces, %s in all ", have, len(f.Have), size(f.Size))
				}
			}
		}
	}
}

// plain removes what could confuse the terminal from a name chosen by a stranger.
func plain(name string) string { return peer.SafeName(name) }

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
