// fake-modelhub is a test-only stand-in for Hugging Face and ModelScope that
// a real-host test run points the platform at: it serves the model
// repositories under a directory with the requests, answers and errors the
// platform's registration and download paths rely on. See README.md.
//
//	fake-modelhub seed  --root DIR
//	fake-modelhub cert  --dir DIR --hosts NAME,IP,...
//	fake-modelhub serve --root DIR [--listen ADDR] [--lfs-listen ADDR [--lfs-url URL]]
//	                    [--tls-cert FILE --tls-key FILE] [--tokens T1,T2 [--private]]
//	                    [--rate-limit-kib N] [--access-log FILE]
//
// It is test infrastructure and is not part of any release package.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fake-modelhub:", err)
		os.Exit(2)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: fake-modelhub seed|cert|serve [flags]")
	}
	switch args[0] {
	case "seed":
		flags := flag.NewFlagSet("seed", flag.ContinueOnError)
		root := flags.String("root", "", "directory holding the repositories as <org>/<name>/")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *root == "" {
			return errors.New("seed: --root is required")
		}
		dir, err := seed(*root)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "seeded %s at %s\n", DefaultRepo, dir)
		return nil
	case "cert":
		flags := flag.NewFlagSet("cert", flag.ContinueOnError)
		dir := flags.String("dir", "", "directory for ca.pem, ca-key.pem, cert.pem and key.pem")
		hosts := flags.String("hosts", "", "comma-separated names and IP addresses clients reach the hub (and its LFS address) at")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *dir == "" || len(splitHosts(*hosts)) == 0 {
			return errors.New("cert: --dir and --hosts are required")
		}
		ca, err := issueCert(*dir, splitHosts(*hosts), time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "certificate for %s in %s, signed by %s\n", strings.Join(splitHosts(*hosts), ", "), *dir, ca)
		return nil
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, args[1:], stdout)
	}
	return fmt.Errorf("unknown command %q: use seed, cert or serve", args[0])
}

// serve runs the hub until ctx ends.
func serve(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	root := flags.String("root", "", "directory holding the repositories as <org>/<name>/")
	listen := flags.String("listen", "127.0.0.1:8890", "address to listen on")
	rateKiB := flags.Int64("rate-limit-kib", 0, "cap each file response at this many KiB/s (0: no cap)")
	logPath := flags.String("access-log", "", "write one JSON line per request to this file (- for stdout)")
	lfsListen := flags.String("lfs-listen", "", "serve LFS files on this second address and redirect to it, as the Hub redirects to its CDN (default: the hub's own address)")
	lfsURL := flags.String("lfs-url", "", "the address clients reach --lfs-listen at (default http(s)://<lfs-listen>)")
	tokens := flags.String("tokens", "", "comma-separated Hugging Face tokens taken as a login; any other Authorization is refused")
	private := flags.Bool("private", false, "Hugging Face repositories need one of --tokens; without one they answer as a missing repository does")
	tlsCert := flags.String("tls-cert", "", "serve https with this certificate (cert.pem from the cert command)")
	tlsKey := flags.String("tls-key", "", "the certificate's key (key.pem)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *root == "" {
		return errors.New("serve: --root is required")
	}
	if *rateKiB < 0 {
		return errors.New("serve: --rate-limit-kib must not be negative")
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		return errors.New("serve: --tls-cert and --tls-key go together")
	}
	if *private && strings.TrimSpace(*tokens) == "" {
		return errors.New("serve: --private needs --tokens")
	}
	scheme := "http"
	if *tlsCert != "" {
		scheme = "https"
	}
	if *lfsURL != "" && *lfsListen == "" {
		return errors.New("serve: --lfs-url needs --lfs-listen")
	}
	if *lfsListen != "" && *lfsURL == "" {
		// The redirect names this address, so it must be one a client can dial.
		if host, _, err := net.SplitHostPort(*lfsListen); err != nil || host == "" || net.ParseIP(host).IsUnspecified() {
			return errors.New("serve: --lfs-listen on every interface needs --lfs-url, the address clients reach it at")
		}
	}
	repos, err := loadRepositories(*root)
	if err != nil {
		return err
	}
	h := &hub{repos: repos, rateLimit: *rateKiB << 10, log: &accessLog{}, tokens: map[string]bool{}, private: *private}
	for _, token := range strings.Split(*tokens, ",") {
		if token = strings.TrimSpace(token); token != "" {
			h.tokens[token] = true
		}
	}
	switch *logPath {
	case "":
	case "-":
		h.log.out = stdout
	default:
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		h.log.out = f
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	var tlsConfig *tls.Config
	if *tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(*tlsCert, *tlsKey)
		if err != nil {
			ln.Close()
			return err
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		ln = tls.NewListener(ln, tlsConfig)
	}
	var servers []*http.Server
	if *lfsListen != "" {
		lfsLn, err := net.Listen("tcp", *lfsListen)
		if err != nil {
			ln.Close()
			return err
		}
		if tlsConfig != nil {
			lfsLn = tls.NewListener(lfsLn, tlsConfig)
		}
		h.lfsBase = strings.TrimRight(*lfsURL, "/")
		if h.lfsBase == "" {
			h.lfsBase = scheme + "://" + lfsLn.Addr().String()
		}
		lfsSrv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, lfsSrv)
		go func() { _ = lfsSrv.Serve(lfsLn) }()
		fmt.Fprintf(stdout, "lfs files at %s\n", h.lfsBase)
	}
	ids := make([]string, 0, len(repos))
	for id := range repos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Fprintf(stdout, "repository %s commit %s files %d\n", id, repos[id].Commit, len(repos[id].Files))
	}
	fmt.Fprintf(stdout, "serving %s://%s\n", scheme, ln.Addr())
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	servers = append(servers, srv)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, s := range servers {
			_ = s.Shutdown(shutdown)
		}
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
