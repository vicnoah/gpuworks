package proto

import "testing"

func TestHealthAnswerReady(t *testing.T) {
	for _, c := range []struct {
		probe  string
		status int
		ready  bool
	}{
		{"", 200, true}, {"", 204, false}, {"", 404, false}, {"", 503, false},
		{HealthProbeResponds, 200, true}, {HealthProbeResponds, 204, true}, {HealthProbeResponds, 404, true},
		{HealthProbeResponds, 499, true}, {HealthProbeResponds, 500, false}, {HealthProbeResponds, 503, false},
		{HealthProbeResponds, 101, false},
		// A probe this agent does not know is held to the default.
		{"tcp", 404, false},
	} {
		if got := HealthAnswerReady(c.probe, c.status); got != c.ready {
			t.Errorf("HealthAnswerReady(%q, %d) = %v, want %v", c.probe, c.status, got, c.ready)
		}
	}
}
