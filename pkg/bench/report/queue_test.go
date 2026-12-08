package report

import (
	"strings"
	"testing"
	"time"
)

// The report states the wait for admission apart from the measurement window,
// as observed with its clocks named; with no admission recorded the wait is
// unknown, never zero (ADR 0124, reporting standard "时序、吞吐与统计解释").
func TestReportStatesTheQueueWaitWithItsSource(t *testing.T) {
	created := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	admitted := created.Add(90*time.Second + 500*time.Millisecond)
	for name, tc := range map[string]struct {
		state    string
		admitted *time.Time
		want     []string
		unwanted []string
	}{
		"admitted after a wait": {
			state: "done", admitted: &admitted,
			want: []string{
				"| Admitted | 2026-12-04T08:01:30Z |",
				"| Queue wait | 90.500 s (observed; created_at from the server that accepted the create, admitted_at from the admitting server's clock) |",
			},
		},
		"still queued": {
			state: "queued",
			want:  []string{"| Queue wait | still queued |"}, unwanted: []string{"| Admitted |"},
		},
		// A run from before admission was recorded, or one canceled while it
		// waited, has no admission: its wait is not claimed.
		"no admission recorded": {
			state: "done",
			want:  []string{"| Queue wait | unknown (no admission recorded) |"}, unwanted: []string{"| Admitted |", "0.000 s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := Run{ID: 9, Name: "queue", Model: "m", State: tc.state, CreatedAt: created, AdmittedAt: tc.admitted, Dataset: []byte(`{"kind":"random","input_tokens":8,"output_tokens":4}`), Search: []byte(`{"concurrency":1}`), Points: []Point{{Concurrency: 1, Success: 1}}}
			doc, err := Render("markdown", run)
			if err != nil {
				t.Fatal(err)
			}
			body := string(doc.Body)
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("markdown missing %q:\n%s", want, body)
				}
			}
			for _, unwanted := range tc.unwanted {
				if strings.Contains(body, unwanted) {
					t.Errorf("markdown has %q:\n%s", unwanted, body)
				}
			}
			html, err := Render("html", run)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(html.Body), "<th>Queue wait</th>") {
				t.Errorf("html has no queue wait row:\n%s", html.Body)
			}
		})
	}
}
