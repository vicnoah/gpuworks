package storageremount

import (
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Decision 4: only a mount whose options are outdated, or not reported, is
// remounted, and only on an online node whose agent can and where no live
// instance reads the storage. The first reason that applies is the answer.
func TestDecideRemountsOnlyAnOutdatedOrUnreportedMountNobodyReads(t *testing.T) {
	outdated := Check{Status: proto.CheckWarn, Code: messages.CheckStorageMountOptionsOutdated}
	unknown := Check{Status: proto.CheckSkip, Code: messages.CheckStorageMountOptionsUnknown}
	offline := &Refusal{Code: messages.ErrorStorageRemountNodeOffline, Message: "the node is offline"}
	notNeeded := &Refusal{Code: messages.ErrorStorageRemountNotNeeded, Message: "the node's mount needs no remount"}
	tooOld := &Refusal{Code: messages.ErrorStorageRemountAgentTooOld, Message: "the node's agent cannot remount a storage; upgrade it"}
	for name, tc := range map[string]struct {
		check           Check
		online, capable bool
		readers         int
		want            *Refusal
	}{
		"outdated":                 {outdated, true, true, 0, nil},
		"not reported":             {unknown, true, true, 0, nil},
		"current":                  {Check{Status: proto.CheckPass}, true, true, 0, notNeeded},
		"not mounted":              {Check{Status: proto.CheckSkip, Code: messages.CheckStorageMountOptionsNotMounted}, true, true, 0, notNeeded},
		"no check":                 {Check{}, true, true, 0, notNeeded},
		"offline":                  {outdated, false, true, 0, offline},
		"check says offline":       {Check{Status: proto.CheckSkip, Code: messages.CheckStorageMountOptionsNodeOffline}, true, true, 0, offline},
		"offline beats not needed": {Check{Status: proto.CheckPass}, false, false, 3, offline},
		"agent too old":            {outdated, true, false, 0, tooOld},
		"too old beats in use":     {outdated, true, false, 2, tooOld},
		"in use": {outdated, true, true, 2, &Refusal{Code: proto.ErrorStorageRemountInUse,
			Params: map[string]any{"instances": 2}, Message: "2 running instance(s) read the storage on this node"}},
	} {
		if got := Decide(tc.check, tc.online, tc.capable, tc.readers); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestInvalidNodesNamesWhatIsWrongWithTheList(t *testing.T) {
	many := strings.Split(strings.Repeat("x,", MaxNodes), ",") // MaxNodes+1 names
	enough := make([]string, MaxNodes)
	for i := range enough {
		enough[i] = strings.Repeat("n", i+1)
	}
	for name, tc := range map[string]struct {
		uuids []string
		want  string
	}{
		"nil":       {nil, "the list is empty"},
		"empty":     {[]string{}, "the list is empty"},
		"too many":  {many, "more than 256 nodes"},
		"blank":     {[]string{"a", " "}, "a node is empty"},
		"duplicate": {[]string{"a", "b", "a"}, "node a is listed twice"},
		"one":       {[]string{"a"}, ""},
		"the most":  {enough, ""},
	} {
		if got := InvalidNodes(tc.uuids); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
