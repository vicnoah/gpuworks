package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// GET /deployments/{id}/events takes since and until (RFC 3339, both ends
// included) and answers only the entries written in that window, so the
// service page's log stream shows the events of the time range it shows the
// logs of. Without them the newest page is answered as before (GWKS-948).
func TestDeploymentEventsReadOnlyTheWindow(t *testing.T) {
	h := newEventsHarness(t, "api_events_window")
	depID := h.instance.DeploymentID
	base := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	// Each row its own milestone (state), so none folds into its neighbour.
	rows := []store.InstanceEvent{
		{DeploymentID: depID, Kind: store.EventKindLifecycle, Code: store.EventReplicaRebuilt, Data: `{"replica":1,"state":"r1"}`, CreatedAt: base},
		{DeploymentID: depID, Kind: store.EventKindLifecycle, Code: store.EventReplicaRebuilt, Data: `{"replica":2,"state":"r2"}`, CreatedAt: base.Add(time.Hour)},
		{DeploymentID: depID, Kind: store.EventKindLifecycle, Code: store.EventReplicaRebuilt, Data: `{"replica":3,"state":"r3"}`, CreatedAt: base.Add(2 * time.Hour)},
	}
	if err := h.store.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/deployments/" + strconv.FormatUint(uint64(depID), 10) + "/events"
	replicas := func(query string) string {
		rec := h.get(t, path+query)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d %s", path, query, rec.Code, rec.Body.String())
		}
		var page struct {
			Items []struct {
				ID        uint           `json:"id"`
				Code      string         `json:"code"`
				Params    map[string]any `json:"params"`
				CreatedAt string         `json:"created_at"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, item := range page.Items {
			if item.Code == store.EventReplicaRebuilt {
				out = append(out, strconv.FormatFloat(item.Params["replica"].(float64), 'f', -1, 64)+"@"+item.CreatedAt)
			}
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct{ query, want string }{
		{"?since=2026-10-01T08:30:00Z&until=2026-10-01T09:30:00Z", "2@2026-10-01T09:00:00Z"},
		{"?since=2026-10-01T09:00:00Z&until=2026-10-01T10:00:00Z", "3@2026-10-01T10:00:00Z,2@2026-10-01T09:00:00Z"},
		// Milliseconds, as the console writes a range picked on the page.
		{"?since=2026-10-01T07:59:59.999Z&until=2026-10-01T08:00:00.001Z", "1@2026-10-01T08:00:00Z"},
		{"?since=2026-10-01T09:00:00%2B01:00", "3@2026-10-01T10:00:00Z,2@2026-10-01T09:00:00Z,1@2026-10-01T08:00:00Z"},
		{"?until=2026-10-01T08:59:59Z", "1@2026-10-01T08:00:00Z"},
		{"?since=2026-10-01T10:00:01Z&until=2026-10-01T11:00:00Z", ""},
		{"", "3@2026-10-01T10:00:00Z,2@2026-10-01T09:00:00Z,1@2026-10-01T08:00:00Z"},
	} {
		if got := replicas(c.query); got != c.want {
			t.Errorf("GET %s%s = %q, want %q", path, c.query, got, c.want)
		}
	}
	// The wire answer is the timeline's own page, literally: the one entry
	// in the window, and nothing about the window itself.
	want := fmt.Sprintf(`{"items":[{"id":%d,"kind":"lifecycle","code":"REPLICA_REBUILT","params":{"replica":2,"state":"r2"},"created_at":"2026-10-01T09:00:00Z"}]}`, rows[1].ID)
	if rec := h.get(t, path+"?since=2026-10-01T08:30:00Z&until=2026-10-01T09:30:00Z"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("windowed page = %d %s, want %s", rec.Code, rec.Body.String(), want)
	}
	// The cursor pages within the window.
	rec := h.get(t, path+"?since=2026-10-01T08:30:00Z&until=2026-10-01T10:30:00Z&limit=1")
	var first struct {
		Items []struct {
			ID uint `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil || len(first.Items) != 1 {
		t.Fatalf("first page = %s (%v)", rec.Body.String(), err)
	}
	next := "?since=2026-10-01T08:30:00Z&until=2026-10-01T10:30:00Z&limit=5&before=" + strconv.FormatUint(uint64(first.Items[0].ID), 10)
	if got := replicas(next); got != "2@2026-10-01T09:00:00Z" {
		t.Errorf("second page of the window = %q, want only replica 2", got)
	}
}

// A bound that is not an RFC 3339 time, or an until before since, is a 400
// naming the field, as on the scheduling history.
func TestDeploymentEventsRejectAnInvalidWindow(t *testing.T) {
	h := newEventsHarness(t, "api_events_window_invalid")
	path := "/api/v1/deployments/" + strconv.FormatUint(uint64(h.instance.DeploymentID), 10) + "/events"
	for _, c := range []struct{ query, body string }{
		{"?since=yesterday", `{"code":"FIELD_INVALID","error":"since is an RFC 3339 time","params":{"field":"since"}}`},
		{"?until=1792919043000", `{"code":"FIELD_INVALID","error":"until is an RFC 3339 time","params":{"field":"until"}}`},
		{"?since=2026-10-01T10:00:00Z&until=2026-10-01T09:00:00Z", `{"code":"FIELD_INVALID","error":"until is not before since","params":{"field":"until"}}`},
	} {
		rec := h.get(t, path+c.query)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != c.body {
			t.Errorf("GET %s%s = %d %s, want 400 %s", path, c.query, rec.Code, rec.Body.String(), c.body)
		}
	}
}
