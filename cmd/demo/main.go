// The online demo: simulated students who share files with the real peer code.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Arpan7125/baant/internal/demo"
)

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	config := demo.Defaults
	if hops := os.Getenv("TRUST_PROXY_HOPS"); hops != "" {
		n, err := strconv.Atoi(hops)
		if err != nil || n < 0 {
			log.Fatal("TRUST_PROXY_HOPS must be a number")
		}
		config.ProxyHop = n
	}
	rooms := demo.NewServer(config)
	server := &http.Server{Addr: ":" + port, Handler: rooms.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		for range time.Tick(30 * time.Second) {
			rooms.Sweep()
		}
	}()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		<-ctx.Done()
		finish, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(finish)
	}()
	log.Printf("The Baant demo is on http://localhost:%s", port)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-finished // ListenAndServe returns before the last requests are answered
	rooms.Close()
}
