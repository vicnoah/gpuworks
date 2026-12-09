// Package distributed plays the multi-node launch of the engines the fake
// engine stands in for: vLLM's multiprocessing backend (--nnodes, --node-rank,
// --headless, --master-addr, --master-port) and SGLang's (--nnodes,
// --node-rank, --dist-init-addr). It reads those flags the way the engine
// does, refuses what the engine refuses, and joins the ranks over TCP so a
// lost rank or a cut between nodes is something the other side notices.
package distributed

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// The dialects the fake engine speaks; the values are its --dialect values.
const (
	VLLM   = "vllm"
	SGLang = "sglang"
)

// Defaults the engines apply when a flag is absent. vLLM's master port is
// 29501 (ParallelConfig.master_port); the platform always passes its own.
const (
	vllmDefaultMasterAddr = "127.0.0.1"
	vllmDefaultMasterPort = 29501
)

// Each engine's spellings of the parallel sizes, as its argument parser
// accepts them (vLLM's from arg_utils.py, SGLang's from its parallel argument
// group). They are written out here rather than taken from the platform's
// tables: the fixture stands for the engine, so a spelling the platform gets
// wrong must not be accepted because the platform says so.
var (
	vllmTPFlags     = []string{"--tensor-parallel-size", "-tp"}
	vllmPPFlags     = []string{"--pipeline-parallel-size", "-pp"}
	vllmDPFlags     = []string{"--data-parallel-size", "-dp"}
	vllmNNodesFlags = []string{"--nnodes", "-n"}
	vllmRankFlags   = []string{"--node-rank", "-r"}
	// SGLang declares --tp-size/--tensor-parallel-size and
	// --dp-size/--data-parallel-size; --tp and --dp are the argument parser's
	// unambiguous abbreviations of them. --pp is not accepted: it abbreviates
	// several flags (--pp-size, --pp-max-micro-batch-size, ...), which
	// argparse refuses.
	sglangTPFlags   = []string{"--tp-size", "--tp", "--tensor-parallel-size"}
	sglangPPFlags   = []string{"--pp-size", "--pipeline-parallel-size"}
	sglangDPFlags   = []string{"--dp-size", "--dp", "--data-parallel-size"}
	sglangDistFlags = []string{"--dist-init-addr", "--nccl-init-addr"}
	// vLLM-only multi-node flags SGLang's parser does not know.
	vllmOnlyFlags = []string{"--headless", "--master-addr", "--master-port", "--distributed-executor-backend"}
)

// Launch is one rank's view of its group, read from its argv.
type Launch struct {
	Dialect  string
	NNodes   int
	NodeRank int
	// Headless is vLLM's --headless: the rank runs workers and no API server.
	Headless bool
	// MasterAddr and MasterPort are the rendezvous: the address rank 0
	// listens on and every other rank dials (vLLM --master-addr/--master-port,
	// SGLang --dist-init-addr).
	MasterAddr string
	MasterPort int
	// WorldSize is the group's total rank count across nodes (dp × pp × tp).
	// Every node of one group must agree on it.
	WorldSize int
}

// Leader says the rank is the one that listens for the others and, for both
// engines, the only one that serves the OpenAI API.
func (l *Launch) Leader() bool { return l.NodeRank == 0 }

// Rendezvous is the leader's host:port.
func (l *Launch) Rendezvous() string {
	return net.JoinHostPort(l.MasterAddr, strconv.Itoa(l.MasterPort))
}

// UsageError is a refusal the engine's argument parser makes before anything
// starts (argparse exits 2); other refusals are configuration errors raised
// while building the engine config (a Python exception, exit 1).
type UsageError struct{ msg string }

func (e *UsageError) Error() string { return e.msg }

func usage(format string, args ...any) error {
	return &UsageError{msg: fmt.Sprintf(format, args...)}
}

// ExitCode is the status the engine exits with for a refusal.
func ExitCode(err error) int {
	var u *UsageError
	if errors.As(err, &u) {
		return 2
	}
	return 1
}

// Parse reads a rank's multi-node launch from argv in the given dialect. A
// single-node launch returns nil and no error.
func Parse(dialect string, args []string) (*Launch, error) {
	switch dialect {
	case VLLM:
		return parseVLLM(args)
	case SGLang:
		return parseSGLang(args)
	}
	return nil, fmt.Errorf("unknown dialect %q", dialect)
}

// parseVLLM checks a launch in the order vLLM does: the argument parser,
// then `vllm serve`'s headless check, then EngineArgs.create_engine_config
// (data-parallel backend, world size, rank range), then ParallelConfig's
// field bounds and backend. The shapes the fixture does not model come last.
func parseVLLM(args []string) (*Launch, error) {
	nnodes, err := intFlag(args, vllmNNodesFlags, 1)
	if err != nil {
		return nil, err
	}
	rank, err := intFlag(args, vllmRankFlags, 0)
	if err != nil {
		return nil, err
	}
	tp, pp, dp, err := sizes(args, vllmTPFlags, vllmPPFlags, vllmDPFlags)
	if err != nil {
		return nil, err
	}
	apiServers := 0
	if raw := value(args, "--api-server-count", "-asc"); raw != "" {
		if apiServers, err = strconv.Atoi(raw); err != nil {
			return nil, usage("argument --api-server-count/-asc: invalid int value: '%s'", raw)
		}
	}
	headless := hasFlag(args, "--headless")
	if headless && apiServers > 0 {
		return nil, fmt.Errorf("--api-server-count=%d cannot be used with --headless (no API servers are started in headless mode).", apiServers)
	}
	world := dp * pp * tp
	if nnodes > 1 {
		if dpb := value(args, "--data-parallel-backend", "-dpb"); dpb != "" && dpb != "mp" {
			return nil, fmt.Errorf("Invalid data-parallel launch options: `--nnodes %d` requires `--data-parallel-backend mp`; got `--data-parallel-backend %s`. Use the MP backend or set `--nnodes 1`.", nnodes, dpb)
		}
		if world%nnodes != 0 {
			return nil, fmt.Errorf("Invalid data-parallel launch options: `--nnodes %d` must evenly divide the total world size (%d). Adjust `--nnodes`, `--data-parallel-size`, `--pipeline-parallel-size`, `--tensor-parallel-size`, or `--prefill-context-parallel-size`.", nnodes, world)
		}
		if rank < 0 || rank >= nnodes {
			return nil, fmt.Errorf("Invalid data-parallel launch options: `--node-rank` must be between 0 and %d; got `--node-rank %d`. Set it to this node's zero-based index.", nnodes-1, rank)
		}
	}
	// ParallelConfig declares nnodes ge=1 and node_rank ge=0.
	if nnodes < 1 {
		return nil, fmt.Errorf("1 validation error for ParallelConfig\nnnodes\n  Input should be greater than or equal to 1 [input_value=%d]", nnodes)
	}
	if rank < 0 {
		return nil, fmt.Errorf("1 validation error for ParallelConfig\nnode_rank\n  Input should be greater than or equal to 0 [input_value=%d]", rank)
	}
	if nnodes == 1 {
		if headless {
			// Single-node --headless starts data-parallel engines that wait for
			// a front end elsewhere; nothing the platform launches.
			return nil, fmt.Errorf("fake-engine does not model headless data-parallel engines (--headless without --nnodes > 1)")
		}
		return nil, nil
	}
	backend := value(args, "--distributed-executor-backend")
	switch backend {
	case "", "mp":
		// Unset on CUDA with nnodes > 1 resolves to mp.
	case "uni", "external_launcher":
		return nil, fmt.Errorf("fake-engine models only the mp backend across nodes, not --distributed-executor-backend %s", backend)
	default:
		return nil, fmt.Errorf("nnodes > 1 can only be set when distributed executor backend is mp, uni or external_launcher.")
	}
	switch {
	case dp > 1:
		// vLLM runs data parallelism across nodes; the platform does not
		// launch it and the fixture does not model it.
		return nil, fmt.Errorf("fake-engine does not model data parallelism across nodes (--data-parallel-size %d with --nnodes %d)", dp, nnodes)
	case rank > 0 && !headless:
		// vLLM's multi-node recipe runs every rank but the first --headless;
		// a second API server on a worker node is not something the fixture
		// stands in for.
		return nil, fmt.Errorf("fake-engine models rank %d only as a --headless worker; only rank 0 serves the API", rank)
	case rank == 0 && headless:
		return nil, fmt.Errorf("fake-engine does not model a headless rank 0 (headless data-parallel engines)")
	}
	addr := value(args, "--master-addr")
	if addr == "" {
		addr = vllmDefaultMasterAddr
	}
	port := vllmDefaultMasterPort
	if raw := value(args, "--master-port"); raw != "" {
		if port, err = strconv.Atoi(raw); err != nil {
			return nil, usage("argument --master-port: invalid int value: '%s'", raw)
		}
	}
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid --master-port %d", port)
	}
	return &Launch{Dialect: VLLM, NNodes: nnodes, NodeRank: rank, Headless: headless, MasterAddr: addr, MasterPort: port, WorldSize: world}, nil
}

func parseSGLang(args []string) (*Launch, error) {
	if hasFlag(args, "--pp") || value(args, "--pp") != "" {
		return nil, usage("launch_server.py: error: ambiguous option: --pp could match --pp-size, --pp-max-micro-batch-size, --pp-async-batch-depth")
	}
	for _, flag := range vllmOnlyFlags {
		if hasFlag(args, flag) || value(args, flag) != "" {
			return nil, usage("launch_server.py: error: unrecognized arguments: %s", flag)
		}
	}
	nnodes, err := intFlag(args, []string{"--nnodes"}, 1)
	if err != nil {
		return nil, err
	}
	rank, err := intFlag(args, []string{"--node-rank"}, 0)
	if err != nil {
		return nil, err
	}
	tp, pp, dp, err := sizes(args, sglangTPFlags, sglangPPFlags, sglangDPFlags)
	if err != nil {
		return nil, err
	}
	if nnodes < 1 {
		return nil, fmt.Errorf("fake-engine: --nnodes must be at least 1, got %d", nnodes)
	}
	// check_server_args, in its order.
	if (tp*pp)%nnodes != 0 {
		return nil, fmt.Errorf("AssertionError: tp_size must be divisible by number of nodes")
	}
	if dp > 1 && nnodes != 1 {
		return nil, fmt.Errorf("AssertionError: multi-node data-parallel replicas are not supported; use attention DP (--attn-dp-size) across nodes")
	}
	if nnodes == 1 {
		return nil, nil
	}
	if rank < 0 || rank >= nnodes {
		// torch.distributed refuses a rank outside the group; the wording is
		// the fixture's.
		return nil, fmt.Errorf("fake-engine: --node-rank %d is outside [0, %d)", rank, nnodes)
	}
	raw := value(args, sglangDistFlags...)
	if raw == "" {
		// Without it every node rendezvouses on its own loopback and the
		// group never meets; the real engine hangs there.
		return nil, fmt.Errorf("fake-engine: --nnodes %d needs --dist-init-addr host:port (each node would otherwise rendezvous on its own loopback)", nnodes)
	}
	host, portText, err := net.SplitHostPort(raw)
	if err != nil {
		return nil, fmt.Errorf("fake-engine: --dist-init-addr %q is not host:port: %v", raw, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("fake-engine: --dist-init-addr port %q is not a port", portText)
	}
	return &Launch{Dialect: SGLang, NNodes: nnodes, NodeRank: rank, MasterAddr: host, MasterPort: port, WorldSize: tp * pp}, nil
}

// sizes reads tp, pp and dp, each defaulting to 1.
func sizes(args []string, tpFlags, ppFlags, dpFlags []string) (int, int, int, error) {
	tp, err := intFlag(args, tpFlags, 1)
	if err != nil {
		return 0, 0, 0, err
	}
	pp, err := intFlag(args, ppFlags, 1)
	if err != nil {
		return 0, 0, 0, err
	}
	dp, err := intFlag(args, dpFlags, 1)
	if err != nil {
		return 0, 0, 0, err
	}
	if tp < 1 || pp < 1 || dp < 1 {
		return 0, 0, 0, fmt.Errorf("parallel sizes must be positive: tp=%d pp=%d dp=%d", tp, pp, dp)
	}
	return tp, pp, dp, nil
}

// intFlag reads an integer flag under any of its spellings. A value that is
// not an integer is refused the way argparse refuses it.
func intFlag(args []string, names []string, fallback int) (int, error) {
	raw := value(args, names...)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, usage("argument %s: invalid int value: '%s'", strings.Join(names, "/"), raw)
	}
	return n, nil
}

// value is the last value given for any of the names: argparse keeps the last
// occurrence, which is how a user flag overrides a template's.
func value(args []string, names ...string) string {
	found := ""
	for i, arg := range args {
		for _, name := range names {
			if arg == name && i+1 < len(args) {
				found = args[i+1]
			}
			if v, ok := strings.CutPrefix(arg, name+"="); ok {
				found = v
			}
		}
	}
	return found
}

func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name {
			return true
		}
	}
	return false
}
