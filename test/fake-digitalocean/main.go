// fake-digitalocean serves internal/testenv/fakedigitalocean, a test-only
// DigitalOcean API with in-memory state, as a standalone process that a
// real-host test run points a DigitalOcean cloud account at (the account's
// endpoint field). See README.md.
//
//	fake-digitalocean --token TOKEN [--listen ADDR] [--settle 5s] [--droplet-limit 25]
//
// It is test infrastructure and is not part of any release package.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gpuworks.ai/gpuworks/internal/testenv/fakedigitalocean"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fake-digitalocean:", err)
		os.Exit(2)
	}
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("fake-digitalocean", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8891", "address to listen on")
	token := flags.String("token", os.Getenv("FAKE_DIGITALOCEAN_TOKEN"), "the API token the account accepts (default $FAKE_DIGITALOCEAN_TOKEN)")
	settle := flags.Duration("settle", 5*time.Second, "how long a new droplet takes to become active, and a power action to complete")
	limit := flags.Int("droplet-limit", 25, "the account's droplet limit")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *token == "" {
		return errors.New("--token (or FAKE_DIGITALOCEAN_TOKEN) is required")
	}
	if *settle < 0 || *limit < 1 {
		return errors.New("--settle must not be negative and --droplet-limit must be at least 1")
	}
	opts := fakedigitalocean.Options{Token: *token, Settle: *settle, DropletLimit: *limit}
	if *settle == 0 {
		opts.Settle = -1 // the package's spelling of "no wait"
	}
	handler, err := fakedigitalocean.NewHandler(opts)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "serving http://%s\n", ln.Addr())
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
