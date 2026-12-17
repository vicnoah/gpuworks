package enrollment

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// ClusterGenerationPath is the question members ask one another about the
// cluster generation (docs/adr/0137-membership-and-cluster-generation.md).
// The asking member says its own generation, the member asked answers with
// its own, and each compares: a member that hears a higher generation for its
// own cluster ID started from data a restore has replaced. The answer is read
// from memory, so it is served while business is closed. It is answered to
// any certificate the cluster authority issued, admitted or not: the members
// that must hear it are the revoked ones. A member that predates the
// question answers 404.
const ClusterGenerationPath = "/_cluster/generation"

// ClusterGeneration is both the question and the answer: a member's cluster
// ID and the generation its data belongs to, a decimal string on the wire.
type ClusterGeneration struct {
	ClusterID  string `json:"cluster_id"`
	Generation uint64 `json:"generation,string"`
}

// maxClusterGeneration bounds a question and an answer alike.
const maxClusterGeneration = 1 << 10

// ErrClusterGenerationQuestionUnknown is a member that answered the question
// with 404: its program predates it, so its generation is unknown.
var ErrClusterGenerationQuestionUnknown = errors.New("the member does not know the cluster generation question")

// EncodeClusterGeneration is the exact wire form of g.
func EncodeClusterGeneration(g ClusterGeneration) ([]byte, error) {
	if !validClusterGenerationID(g.ClusterID) {
		return nil, errors.New("invalid cluster generation")
	}
	return json.Marshal(g)
}

// DecodeClusterGeneration accepts exactly the two fields, a cluster ID of 32
// lower-case hexadecimal digits and a generation in canonical decimal.
func DecodeClusterGeneration(data []byte) (ClusterGeneration, error) {
	reject := func() (ClusterGeneration, error) {
		return ClusterGeneration{}, errors.New("invalid cluster generation")
	}
	if len(data) > maxClusterGeneration {
		return reject()
	}
	fields, err := membershipObject(data, "cluster_id", "generation")
	if err != nil {
		return reject()
	}
	var text string
	if err := json.Unmarshal(fields["generation"], &text); err != nil {
		return reject()
	}
	generation, err := strconv.ParseUint(text, 10, 63)
	if err != nil || strconv.FormatUint(generation, 10) != text {
		return reject()
	}
	var result ClusterGeneration
	if err := json.Unmarshal(fields["cluster_id"], &result.ClusterID); err != nil || !validClusterGenerationID(result.ClusterID) {
		return reject()
	}
	result.Generation = generation
	return result, nil
}

func validClusterGenerationID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 16 && strings.ToLower(id) == id
}

// AskClusterGeneration asks the member at origin for its generation, telling
// it mine. client carries this member's certificate and pins the member's
// key; origin is the member's canonical enrollment origin.
func AskClusterGeneration(ctx context.Context, client *http.Client, origin string, mine ClusterGeneration) (ClusterGeneration, error) {
	if client == nil || !canonicalEnrollmentOrigin(origin) {
		return ClusterGeneration{}, errors.New("the cluster generation question requires a member client and an enrollment origin")
	}
	body, err := EncodeClusterGeneration(mine)
	if err != nil {
		return ClusterGeneration{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+ClusterGenerationPath, bytes.NewReader(body))
	if err != nil {
		return ClusterGeneration{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return ClusterGeneration{}, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return ClusterGeneration{}, ErrClusterGenerationQuestionUnknown
	default:
		return ClusterGeneration{}, &StatusError{Code: response.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxClusterGeneration+1))
	if err != nil {
		return ClusterGeneration{}, err
	}
	return DecodeClusterGeneration(bytes.TrimSuffix(data, []byte("\n")))
}
