package app

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/provision"
	"gpuworks.ai/gpuworks/internal/server/recovery"
)

// The probe endpoint sent recovery.Outcome itself before the API answered
// with dto.NodeRecoveryOutcome, so the DTO is the same wire: for a round with
// every field set, and for one with only the always-present ones, the two
// encode to the same bytes.
func TestRecoveryOutcomeDTOSendsTheRoundsOwnBytes(t *testing.T) {
	for _, o := range []recovery.Outcome{
		{
			NodeUUID: "node-1", Phase: "probe_failed", Action: "restart",
			Probe: provision.ProbeResult{
				Reachable: true, AgentRunning: true, AgentInstalled: true,
				ForeignServerURL: "https://other.example", Detail: "unit points elsewhere",
				Err: errors.New("never on the wire"),
			},
			Recovered: true, SkippedCode: "RECOVERY_SKIPPED_NO_SSH_CREDENTIAL", SkippedReason: "ssh credential is not configured",
			ErrorCode: "SSH_UNREACHABLE", Error: "ssh dial: connection refused",
		},
		{NodeUUID: "node-2", Action: "skipped"},
	} {
		want, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(recoveryOutcomeDTO(o))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("DTO wire = %s\nround's own wire = %s", got, want)
		}
	}
}

// A field added to the round or its probe has to reach the DTO too: both
// types carry the same wire keys in the same order.
func TestRecoveryOutcomeDTOHasEveryWireKeyOfTheRound(t *testing.T) {
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeOf(recovery.Outcome{}), reflect.TypeOf(dto.NodeRecoveryOutcome{})},
		{reflect.TypeOf(provision.ProbeResult{}), reflect.TypeOf(dto.NodeRecoveryProbe{})},
	} {
		if got, want := wireTags(pair[1]), wireTags(pair[0]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s wire tags = %v, want %s's %v", pair[1], got, pair[0], want)
		}
	}
}

func wireTags(typ reflect.Type) []string {
	var tags []string
	for i := 0; i < typ.NumField(); i++ {
		if tag := typ.Field(i).Tag.Get("json"); tag != "-" {
			name, opts, _ := strings.Cut(tag, ",")
			tags = append(tags, name+"|"+opts)
		}
	}
	return tags
}
