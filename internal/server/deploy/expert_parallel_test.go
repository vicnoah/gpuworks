package deploy

import "testing"

func TestExpertParallelAcrossReplicas(t *testing.T) {
	for _, tc := range []struct {
		name     string
		engine   string
		template []string
		user     []string
		want     bool
	}{
		{name: "vllm flag", engine: EngineVLLM, template: []string{"--data-parallel-size", "2", "--enable-expert-parallel"}, want: true},
		{name: "vllm alias", engine: EngineVLLM, user: []string{"-ep"}, want: true},
		{name: "vllm boolean value", engine: EngineVLLM, template: []string{"--enable-expert-parallel=true"}, want: true},
		{name: "user turns the template's off", engine: EngineVLLM, template: []string{"--enable-expert-parallel"}, user: []string{"--no-enable-expert-parallel"}, want: false},
		{name: "explicit false", engine: EngineVLLM, template: []string{"--enable-expert-parallel=false"}, want: false},
		{name: "alias after negation", engine: EngineVLLM, template: []string{"--no-enable-expert-parallel"}, user: []string{"-ep"}, want: true},
		{name: "symbolic", engine: EngineVLLM, template: []string{"--enable-expert-parallel=${EP}"}, want: false},
		{name: "absent", engine: EngineVLLM, template: []string{"--data-parallel-size", "2"}, want: false},
		// SGLang's expert parallelism is sized by --ep-size within the TP
		// world; only vLLM's switch spreads experts over DP replicas.
		{name: "sglang", engine: EngineSGLang, template: []string{"--enable-expert-parallel"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExpertParallelAcrossReplicas(tc.engine, tc.template, tc.user); got != tc.want {
				t.Fatalf("ExpertParallelAcrossReplicas = %v, want %v", got, tc.want)
			}
		})
	}
}
