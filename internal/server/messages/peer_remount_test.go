package messages

import (
	"errors"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A remount that outlasts the copy's one retry ends it with the code of the
// side that refused: the source is unavailable, or the target's storage is,
// with reason=remounting (GWKS-1048).
//
// go test ./internal/server/messages -run '^TestARemountRefusalEndsWithTheRefusingSidesCode$' -count=1
func TestARemountRefusalEndsWithTheRefusingSidesCode(t *testing.T) {
	gate := NewProductError(proto.ErrorStorageRemounting, "the storage mounted on /mnt/a is being remounted; try again", nil)
	for _, target := range []bool{true, false} {
		err := PeerRemountRefused(target, fmt.Errorf("listen: %w", gate))
		var refusal *PeerRemountRefusal
		if !errors.As(err, &refusal) || refusal.Target != target {
			t.Fatalf("PeerRemountRefused(%v) = %#v", target, err)
		}
		outcome := refusal.Outcome()
		want := ErrorPeerSourceUnavailable
		if target {
			want = proto.ErrorPeerTargetStorageUnavailable
		}
		if outcome.Code() != want || outcome.Params()["reason"] != "remounting" || PeerTransferFailureCode(fmt.Errorf("copy: %w", outcome)) != want {
			t.Fatalf("target=%v outcome = %s %v, want %s with reason=remounting", target, outcome.Code(), outcome.Params(), want)
		}
	}
	// A refusal that is not a remount passes through unmarked.
	other := errors.New("insufficient disk space")
	if got := PeerRemountRefused(true, other); got != other {
		t.Fatalf("PeerRemountRefused(other) = %v", got)
	}
	if PeerRemountRefused(true, nil) != nil {
		t.Fatal("PeerRemountRefused(nil) is not nil")
	}
}
