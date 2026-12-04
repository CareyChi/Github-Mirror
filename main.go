package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var version = "dev"

const shutdownTimeout = 30 * time.Second

func main() {
	defaultListen := os.Getenv("LISTEN")
	if defaultListen == "" {
		defaultListen = ":8080"
	}
	listen := flag.String("listen", defaultListen, "HTTP listen address")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	server := &http.Server{
		Addr:              *listen,
		Handler:           newProxy(nil),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", server.Addr)
		serveErr <- server.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	case <-ctx.Done():
		stop()
		// Let running downloads finish for a while, then cut them off.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown timed out after %s, closing remaining connections", shutdownTimeout)
			server.Close()
		}
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}
