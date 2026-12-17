package proto

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A peer image copy's target names its failure with transfer_error_code; an
// older agent's report without it reads as before, and a report with no code
// does not put one on the wire (GWKS-1048).
//
// go test ./internal/proto -run '^TestImageNodeStatusTransferErrorCodeWire$' -count=1
func TestImageNodeStatusTransferErrorCodeWire(t *testing.T) {
	for _, tc := range []struct {
		name, wire, canonical string
		code                  string
	}{
		{
			name:      "coded failure",
			wire:      `{"image_ref":"registry.example/team/runner:v1","state":"failed","transfer_id":"copy-1","source":"peer","message":"write /var/lib/docker/tmp: no space left on device","transfer_error_code":"PEER_TARGET_DISK_FULL"}`,
			canonical: `{"image_ref":"registry.example/team/runner:v1","state":"failed","transfer_id":"copy-1","source":"peer","message":"write /var/lib/docker/tmp: no space left on device","transfer_error_code":"PEER_TARGET_DISK_FULL"}`,
			code:      ErrorPeerTargetDiskFull,
		},
		{
			name:      "older agent without a code",
			wire:      `{"image_ref":"registry.example/team/runner:v1","state":"failed","transfer_id":"copy-1","source":"peer","message":"unexpected EOF"}`,
			canonical: `{"image_ref":"registry.example/team/runner:v1","state":"failed","transfer_id":"copy-1","source":"peer","message":"unexpected EOF"}`,
		},
		{
			name:      "an empty code is omitted",
			wire:      `{"image_ref":"registry.example/team/runner:v1","state":"syncing","transfer_id":"copy-1","transfer_error_code":""}`,
			canonical: `{"image_ref":"registry.example/team/runner:v1","state":"syncing","transfer_id":"copy-1"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status ImageNodeStatus
			if err := json.Unmarshal([]byte(tc.wire), &status); err != nil {
				t.Fatal(err)
			}
			if status.TransferErrorCode != tc.code {
				t.Fatalf("transfer_error_code = %q, want %q", status.TransferErrorCode, tc.code)
			}
			raw, err := json.Marshal(status)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.canonical), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("image status changed on the wire: got %s, want %s", raw, tc.canonical)
			}
		})
	}
}

// The codes a peer copy's target gives are the target-side ones, and their
// wire strings are fixed: PEER_ARCHIVE_TOO_LARGE and PEER_TRANSFER_FAILED
// moved here from the server's messages without changing (GWKS-1048).
//
// go test ./internal/proto -run '^TestPeerTargetErrorCodes$' -count=1
func TestPeerTargetErrorCodes(t *testing.T) {
	wire := map[string]string{
		ErrorPeerReceiveInterrupted:       "PEER_RECEIVE_INTERRUPTED",
		ErrorPeerTargetDiskFull:           "PEER_TARGET_DISK_FULL",
		ErrorPeerCopyInvalid:              "PEER_COPY_INVALID",
		ErrorPeerTargetStorageUnavailable: "PEER_TARGET_STORAGE_UNAVAILABLE",
		ErrorPeerTargetUnsupported:        "PEER_TARGET_UNSUPPORTED",
		ErrorPeerArchiveTooLarge:          "PEER_ARCHIVE_TOO_LARGE",
		ErrorPeerTransferFailed:           "PEER_TRANSFER_FAILED",
		ErrorArchiveLoad:                  "IMAGE_ARCHIVE_LOAD_FAILED",
	}
	for code, want := range wire {
		if code != want {
			t.Errorf("code %q, want wire string %q", code, want)
		}
		if !IsPeerTargetErrorCode(code) {
			t.Errorf("IsPeerTargetErrorCode(%q) = false", code)
		}
	}
	for _, other := range []string{"", ErrorStorageRemounting, "PEER_SOURCE_DISCONNECTED", "PEER_RELAY_BUSY", "PEER_TRANSFER_CANCELED", "PEER_TARGET_UNCONFIRMED", ErrorModelDownloadSourceNotFound} {
		if IsPeerTargetErrorCode(other) {
			t.Errorf("IsPeerTargetErrorCode(%q) = true; only the target's own codes are", other)
		}
	}
}
