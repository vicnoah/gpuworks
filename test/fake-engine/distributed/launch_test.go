package distributed

import (
	"strings"
	"testing"
)

// The argv the platform generates for each rank of a two-node deployment
// (internal/server/deploy's distributed command contracts), which the fixture
// must read as the engines do.
func TestParseReadsThePlatformsDistributedCommands(t *testing.T) {
	cases := []struct {
		name    string
		dialect string
		args    []string
		want    Launch
	}{{
		name:    "vllm head",
		dialect: VLLM,
		args: strings.Fields("serve /model --served-model-name qwen --host 0.0.0.0 --port 30000 --tensor-parallel-size 2 --pipeline-parallel-size 2 " +
			"--distributed-executor-backend mp --nnodes 2 --node-rank 0 --master-addr 10.0.0.1 --master-port 29500 --gpu-memory-utilization 0.9"),
		want: Launch{Dialect: VLLM, NNodes: 2, NodeRank: 0, MasterAddr: "10.0.0.1", MasterPort: 29500, WorldSize: 4},
	}, {
		name:    "vllm headless worker",
		dialect: VLLM,
		args: strings.Fields("serve /model --tensor-parallel-size 2 --pipeline-parallel-size 2 --distributed-executor-backend mp " +
			"--nnodes 2 --node-rank 1 --headless --master-addr 10.0.0.1 --master-port 29500 --enable-prompt-tokens-details --gpu-memory-utilization 0.9"),
		want: Launch{Dialect: VLLM, NNodes: 2, NodeRank: 1, Headless: true, MasterAddr: "10.0.0.1", MasterPort: 29500, WorldSize: 4},
	}, {
		name:    "vllm short spellings and defaults",
		dialect: VLLM,
		args:    strings.Fields("serve /model -tp 2 -n 2 -r 1 --headless"),
		want:    Launch{Dialect: VLLM, NNodes: 2, NodeRank: 1, Headless: true, MasterAddr: "127.0.0.1", MasterPort: 29501, WorldSize: 2},
	}, {
		name:    "vllm equals form, last occurrence wins",
		dialect: VLLM,
		args:    []string{"serve", "/model", "--nnodes=4", "--nnodes=2", "--node-rank=0", "--tensor-parallel-size=4", "--master-port=40000"},
		want:    Launch{Dialect: VLLM, NNodes: 2, NodeRank: 0, MasterAddr: "127.0.0.1", MasterPort: 40000, WorldSize: 4},
	}, {
		name:    "sglang head",
		dialect: SGLang,
		args:    strings.Fields("launch_server --model-path /model --tp-size 4 --host 127.0.0.1 --port 30000 --served-model-name qwen --nnodes 2 --node-rank 0 --dist-init-addr 10.0.0.1:29500"),
		want:    Launch{Dialect: SGLang, NNodes: 2, NodeRank: 0, MasterAddr: "10.0.0.1", MasterPort: 29500, WorldSize: 4},
	}, {
		name:    "sglang follower on port 0, alias spellings",
		dialect: SGLang,
		args:    strings.Fields("launch_server --model-path /model --tp 2 --pipeline-parallel-size 2 --port 0 --nnodes 2 --node-rank 1 --nccl-init-addr [fd00::1]:29500"),
		want:    Launch{Dialect: SGLang, NNodes: 2, NodeRank: 1, MasterAddr: "fd00::1", MasterPort: 29500, WorldSize: 4},
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.dialect, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || *got != tc.want {
				t.Fatalf("Parse = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseSingleNodeIsNotAGroup(t *testing.T) {
	for _, tc := range []struct {
		dialect string
		args    string
	}{
		{VLLM, "serve /model --port 8000 --tensor-parallel-size 2"},
		{VLLM, "--model /model --nnodes 1 --node-rank 0"},
		{SGLang, "launch_server --model-path /model --tp-size 2 --dp-size 2"},
		{SGLang, "launch_server --model-path /model --nnodes 1 --dist-init-addr 10.0.0.1:29500"},
	} {
		got, err := Parse(tc.dialect, strings.Fields(tc.args))
		if err != nil || got != nil {
			t.Fatalf("Parse(%s %q) = %+v, %v; want no group", tc.dialect, tc.args, got, err)
		}
	}
}

// What the engines refuse, the fixture refuses, with the engine's words where
// the engine has them; a parser error exits 2, a config error 1.
func TestParseRefusesWhatTheEngineRefuses(t *testing.T) {
	cases := []struct {
		name    string
		dialect string
		args    string
		want    string
		code    int
	}{
		{"vllm nnodes not an int", VLLM, "serve /m --nnodes two", "argument --nnodes/-n: invalid int value: 'two'", 2},
		{"vllm nnodes zero", VLLM, "serve /m --nnodes 0", "Input should be greater than or equal to 1", 1},
		{"vllm negative rank, one node", VLLM, "serve /m --node-rank -1", "Input should be greater than or equal to 0", 1},
		{"vllm negative rank, two nodes", VLLM, "serve /m --nnodes 2 --node-rank -1 --tensor-parallel-size 2", "`--node-rank` must be between 0 and 1; got `--node-rank -1`", 1},
		{"vllm world size checked before the backend", VLLM, "serve /m --nnodes 2 --distributed-executor-backend ray", "`--nnodes 2` must evenly divide the total world size (1)", 1},
		{"vllm ray backend", VLLM, "serve /m --nnodes 2 --tensor-parallel-size 2 --distributed-executor-backend ray", "nnodes > 1 can only be set when distributed executor backend is mp, uni or external_launcher.", 1},
		{"vllm api server count not an int", VLLM, "serve /m --nnodes 2 --node-rank 1 --headless --api-server-count x", "argument --api-server-count/-asc: invalid int value: 'x'", 2},
		{"vllm ray dp backend", VLLM, "serve /m --nnodes 2 --data-parallel-backend ray", "`--nnodes 2` requires `--data-parallel-backend mp`", 1},
		{"vllm world not divisible", VLLM, "serve /m --nnodes 2 --tensor-parallel-size 3", "`--nnodes 2` must evenly divide the total world size (3)", 1},
		{"vllm rank out of range", VLLM, "serve /m --nnodes 2 --node-rank 2 --headless --tensor-parallel-size 2", "`--node-rank` must be between 0 and 1; got `--node-rank 2`", 1},
		{"vllm headless with api servers", VLLM, "serve /m --nnodes 2 --node-rank 1 --headless --api-server-count 2 --tensor-parallel-size 2", "--api-server-count=2 cannot be used with --headless", 1},
		{"vllm master port not an int", VLLM, "serve /m --nnodes 2 --master-port x --tensor-parallel-size 2", "argument --master-port: invalid int value: 'x'", 2},
		{"vllm worker serving an API", VLLM, "serve /m --nnodes 2 --node-rank 1 --tensor-parallel-size 2", "only as a --headless worker", 1},
		{"vllm headless head", VLLM, "serve /m --nnodes 2 --node-rank 0 --headless --tensor-parallel-size 2", "headless rank 0", 1},
		{"vllm single-node headless", VLLM, "serve /m --headless", "headless data-parallel engines", 1},
		{"vllm data parallel across nodes", VLLM, "serve /m --nnodes 2 --data-parallel-size 2", "data parallelism across nodes", 1},
		{"sglang ambiguous --pp", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 2 --pp 2 --dist-init-addr a:1", "ambiguous option: --pp", 2},
		{"sglang vllm flag", SGLang, "launch_server --model-path /m --nnodes 2 --headless", "unrecognized arguments: --headless", 2},
		{"sglang vllm master flag", SGLang, "launch_server --model-path /m --nnodes 2 --master-addr 10.0.0.1", "unrecognized arguments: --master-addr", 2},
		{"sglang tp not divisible", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 3 --dist-init-addr a:1", "tp_size must be divisible by number of nodes", 1},
		{"sglang dp across nodes", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 2 --dp-size 2 --dist-init-addr a:1", "multi-node data-parallel replicas are not supported", 1},
		{"sglang no dist init addr", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 2", "needs --dist-init-addr", 1},
		{"sglang dist init addr without port", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 2 --dist-init-addr 10.0.0.1", "is not host:port", 1},
		{"sglang rank out of range", SGLang, "launch_server --model-path /m --nnodes 2 --tp-size 2 --node-rank 3 --dist-init-addr a:1", "--node-rank 3 is outside [0, 2)", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.dialect, strings.Fields(tc.args))
			if err == nil {
				t.Fatalf("Parse = %+v, want a refusal containing %q", got, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %q does not contain %q", err, tc.want)
			}
			if code := ExitCode(err); code != tc.code {
				t.Fatalf("exit code %d, want %d", code, tc.code)
			}
		})
	}
}
