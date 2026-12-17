package enrollment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const generationCluster = "0123456789abcdef0123456789abcdef"

// The wire form is exactly two fields, the generation a decimal string.
func TestClusterGenerationWireForm(t *testing.T) {
	raw, err := EncodeClusterGeneration(ClusterGeneration{ClusterID: generationCluster, Generation: 1765000000000})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"cluster_id":"0123456789abcdef0123456789abcdef","generation":"1765000000000"}`; string(raw) != want {
		t.Fatalf("wire = %s, want %s", raw, want)
	}
	decoded, err := DecodeClusterGeneration(raw)
	if err != nil || decoded != (ClusterGeneration{ClusterID: generationCluster, Generation: 1765000000000}) {
		t.Fatalf("round trip = %+v err=%v", decoded, err)
	}
	zero, err := DecodeClusterGeneration([]byte(`{"cluster_id":"` + generationCluster + `","generation":"0"}`))
	if err != nil || zero.Generation != 0 {
		t.Fatalf("generation 0 = %+v err=%v", zero, err)
	}
	for name, body := range map[string]string{
		"number":        `{"cluster_id":"` + generationCluster + `","generation":5}`,
		"negative":      `{"cluster_id":"` + generationCluster + `","generation":"-1"}`,
		"leading zero":  `{"cluster_id":"` + generationCluster + `","generation":"05"}`,
		"too large":     `{"cluster_id":"` + generationCluster + `","generation":"9223372036854775808"}`,
		"missing":       `{"cluster_id":"` + generationCluster + `"}`,
		"extra":         `{"cluster_id":"` + generationCluster + `","generation":"1","leader":"1"}`,
		"duplicate":     `{"cluster_id":"` + generationCluster + `","generation":"1","generation":"2"}`,
		"upper case id": `{"cluster_id":"` + strings.ToUpper(generationCluster) + `","generation":"1"}`,
		"short id":      `{"cluster_id":"0123","generation":"1"}`,
		"not an object": `["x"]`,
		"oversized":     `{"cluster_id":"` + generationCluster + `","generation":"1"` + strings.Repeat(" ", 2000) + `}`,
	} {
		if _, err := DecodeClusterGeneration([]byte(body)); err == nil {
			t.Errorf("%s accepted: %s", name, body)
		}
	}
	if _, err := EncodeClusterGeneration(ClusterGeneration{ClusterID: "x"}); err == nil {
		t.Fatal("an invalid cluster ID was encoded")
	}
}

// The question is posted to the member's origin with the asker's
// generation; a 404 is a member that does not know it, any other status an
// error, and the answer is decoded strictly.
func TestAskClusterGeneration(t *testing.T) {
	var seen ClusterGeneration
	status, answer := http.StatusOK, `{"cluster_id":"`+generationCluster+`","generation":"9"}`+"\n"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ClusterGenerationPath || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &seen); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	mine := ClusterGeneration{ClusterID: generationCluster, Generation: 2}
	got, err := AskClusterGeneration(t.Context(), server.Client(), server.URL, mine)
	if err != nil || got.Generation != 9 || got.ClusterID != generationCluster || seen != mine {
		t.Fatalf("answer %+v err=%v, asked with %+v", got, err, seen)
	}
	status = http.StatusNotFound
	if _, err := AskClusterGeneration(t.Context(), server.Client(), server.URL, mine); !errors.Is(err, ErrClusterGenerationQuestionUnknown) {
		t.Fatalf("404: %v", err)
	}
	status = http.StatusForbidden
	var statusErr *StatusError
	if _, err := AskClusterGeneration(t.Context(), server.Client(), server.URL, mine); !errors.As(err, &statusErr) || statusErr.Code != http.StatusForbidden {
		t.Fatalf("403: %v", err)
	}
	status, answer = http.StatusOK, `{"cluster_id":"`+generationCluster+`"}`
	if _, err := AskClusterGeneration(t.Context(), server.Client(), server.URL, mine); err == nil {
		t.Fatal("an incomplete answer was accepted")
	}
	for _, origin := range []string{"http://example.test", server.URL + "/", server.URL + "/x"} {
		if _, err := AskClusterGeneration(t.Context(), server.Client(), origin, mine); err == nil {
			t.Fatalf("asked a non-canonical origin %s", origin)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	status, answer = http.StatusOK, `{"cluster_id":"`+generationCluster+`","generation":"9"}`
	if _, err := AskClusterGeneration(ctx, server.Client(), server.URL, mine); err == nil {
		t.Fatal("a cancelled question was answered")
	}
}
