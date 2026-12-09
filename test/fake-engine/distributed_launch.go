package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"gpuworks.ai/gpuworks/test/fake-engine/distributed"
)

// joinGroup forms a multi-node launch's group before the engine serves
// anything, as vLLM and SGLang finish torch.distributed initialization before
// their API server starts. It returns nil for a single-node launch. A refused
// launch or a group that does not form ends the process; once formed, a lost
// rank ends it too: the engine core of a group that lost a rank dies, and
// the API server exits with it.
func joinGroup(dialect string, args []string, logf func(string, ...any)) *distributed.Launch {
	launch, err := distributed.Parse(groupDialect(dialect, args), args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake-engine: %v\n", err)
		os.Exit(distributed.ExitCode(err))
	}
	if launch == nil {
		return nil
	}
	role := "worker"
	if launch.Leader() {
		role = "head"
	}
	logf("Multi-node launch: node rank %d of %d (%s), rendezvous %s", launch.NodeRank, launch.NNodes, role, launch.Rendezvous())
	group, err := distributed.Join(context.Background(), launch, distributed.OptionsFromEnv(logf))
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake-engine: %v\n", err)
		os.Exit(1)
	}
	go func() {
		lost := <-group.Lost()
		if launch.Leader() {
			fmt.Fprintf(os.Stderr, "ERROR %s; the engine core is dead, shutting down the API server\n", lost)
		} else {
			fmt.Fprintf(os.Stderr, "ERROR %s; node rank %d exits\n", lost, launch.NodeRank)
		}
		os.Exit(1)
	}()
	return launch
}

// groupDialect is the CLI a multi-node launch is read in: --dialect when the
// command gives one, else the engine the command names. The image's sglang
// alias and a launch_server argv are SGLang's, whose group flags differ from
// vLLM's; the HTTP fixture keeps its own default either way.
func groupDialect(dialect string, args []string) string {
	if valueArg(args, "--dialect") != "" {
		return dialect
	}
	if filepath.Base(os.Args[0]) == distributed.SGLang || hasArg(args, "launch_server") || hasArg(args, "sglang.launch_server") {
		return distributed.SGLang
	}
	return dialect
}

// serveWorker runs a rank other than 0 until its group is lost. A vLLM
// --headless worker serves no HTTP at all. A SGLang rank above 0 serves only
// SGLang's dummy health server on --host:--port (port 0 is the OS's choice):
// /ping, /health and /health_generate answer 200, and /metrics exists only
// with --enable-metrics.
func serveWorker(launch *distributed.Launch, args []string, logf func(string, ...any)) {
	if launch.Dialect == distributed.VLLM {
		logf("Headless node rank %d running; it serves no API", launch.NodeRank)
		select {}
	}
	host := valueArg(args, "--host")
	if host == "" {
		host = "127.0.0.1"
	}
	port := valueArg(args, "--port")
	if port == "" {
		port = "30000"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake-engine: dummy health check server: %v\n", err)
		os.Exit(1)
	}
	metrics := hasArg(args, "--enable-metrics")
	logf("Node rank %d serves the dummy health check server on %s", launch.NodeRank, ln.Addr())
	err = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/ping" || r.URL.Path == "/health" || r.URL.Path == "/health_generate"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/metrics" && metrics:
			// The follower's own registry: process metrics only, no request
			// series, since requests are served on rank 0.
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func hasArg(args []string, name string) bool {
	for _, arg := range args {
		if arg == name {
			return true
		}
	}
	return false
}
