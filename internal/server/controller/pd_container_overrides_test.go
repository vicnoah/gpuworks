package controller

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPDLaunchAppliesContainerOverridesToEveryRank(t *testing.T) {
	f := newPDFixture(t, "pd_container_overrides", prefillOneDecodeAcrossNodes)
	const script = `echo PD_OVERRIDE_MANUAL_MARKER ${GPUWORKS_PD_ROLE} ${GPUWORKS_NODE_RANK}; exec vllm serve /model`
	overrides, err := json.Marshal(map[string]any{
		"env":          map[string]string{"PD_OVERRIDE_TEST": "enabled"},
		"shm_bytes":    int64(4 << 30),
		"docker_args":  []string{"--ulimit", "nofile=65536:65536"},
		"extra_mounts": []map[string]any{{"host_path": "/srv/data", "container_path": "/data", "read_only": true}},
		"command_mode": "manual",
		"cmd_display":  script,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.DB().Model(f.dep).Update("container_overrides", string(overrides)).Error; err != nil {
		t.Fatal(err)
	}
	insts := f.reconcile(t)
	if len(insts) != 3 {
		t.Fatalf("instances = %d, want prefill, decode leader and follower", len(insts))
	}
	for _, inst := range insts {
		spec := desiredOf(t, inst)
		if spec.Env["PD_OVERRIDE_TEST"] != "enabled" || spec.ShmBytes != 4<<30 {
			t.Errorf("%s env/shm = %v/%d", inst.Role, spec.Env, spec.ShmBytes)
		}
		if strings.Join(spec.DockerArgs, " ") != "--ulimit nofile=65536:65536" {
			t.Errorf("%s docker args = %v", inst.Role, spec.DockerArgs)
		}
		found := false
		for _, mount := range spec.Mounts {
			if mount.Source == "/srv/data" && mount.Target == "/data" && mount.ReadOnly {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing read-only mount: %v", inst.Role, spec.Mounts)
		}
		if spec.CommandMode != "manual" || !strings.Contains(strings.Join(spec.Argv, " "), "PD_OVERRIDE_MANUAL_MARKER") {
			t.Errorf("%s command mode/argv = %s/%v", inst.Role, spec.CommandMode, spec.Argv)
		}
	}
}
