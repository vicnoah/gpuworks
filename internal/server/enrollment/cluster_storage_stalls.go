package enrollment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// ClusterStorageStallsPath is the member-authenticated question a member's
// enrollment listener answers with its storage stall warning
// (docs/adr/0125-storage-stalls-against-the-election-timeout.md). The answer
// reads the member's in-memory window and the storage tier its installation
// records, never the database, so it is served while business is closed.
// A member that predates the question answers 404.
const ClusterStorageStallsPath = "/_cluster/storage-stalls"

// ClusterStorageStallsResponse is a member's answer: StorageStalls is nil
// while the member gives no warning.
type ClusterStorageStallsResponse struct {
	StorageStalls *ClusterStorageStalls `json:"storage_stalls,omitempty"`
}

// ClusterStorageStalls is one member's storage stall warning: the code
// (messages.ErrorClusterStalls*) and its parameters. Durations are whole
// milliseconds. SuggestedTier and Steps are set for the code that names a
// tier, LimitMS for the code that finds none.
type ClusterStorageStalls struct {
	Code              string    `json:"code"`
	Tier              string    `json:"tier"`
	RecordedTier      string    `json:"recorded_tier,omitempty"`
	ElectionTimeoutMS int64     `json:"election_timeout_ms"`
	ThresholdMS       int64     `json:"threshold_ms"`
	LogWriteMaxMS     int64     `json:"log_write_max_ms"`
	LoopLateMaxMS     int64     `json:"loop_late_max_ms"`
	OverMinutes       int       `json:"over_minutes"`
	WindowMinutes     int       `json:"window_minutes"`
	SuggestedTier     string    `json:"suggested_tier,omitempty"`
	Steps             []string  `json:"steps,omitempty"`
	LimitMS           int64     `json:"limit_ms,omitempty"`
	Since             time.Time `json:"since"`
}

// ErrStorageStallsQuestionUnknown is returned when the member answers the
// storage stall question with 404: its program predates the question, so
// whether it stalls is unknown, which is not the same as no warning.
var ErrStorageStallsQuestionUnknown = errors.New("the member does not know the storage stall question")

// ClusterStorageStalls asks the member behind this client for its storage
// stall warning, authenticated with the caller's member certificate.
// expectedPeer, when not empty, is the member key fingerprint the endpoint
// must present.
func (c *Client) ClusterStorageStalls(ctx context.Context, certificate, key []byte, expectedPeer string) (*ClusterStorageStalls, error) {
	data, _, err := c.memberRequestForPeerWithBodyAndKey(ctx, certificate, key, ClusterStorageStallsPath, []byte("{}"), 16<<10, expectedPeer, http.StatusOK)
	var status *StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return nil, ErrStorageStallsQuestionUnknown
	}
	if err != nil {
		return nil, err
	}
	var response ClusterStorageStallsResponse
	if err := json.Unmarshal(data, &response); err != nil || (response.StorageStalls != nil && response.StorageStalls.Code == "") {
		return nil, errors.New("storage stall answer rejected")
	}
	return response.StorageStalls, nil
}
