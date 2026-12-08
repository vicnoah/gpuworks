package automation

// EventScheduleActionSkipped is a schedule's order not carried out because
// the whole server's limit would refuse it as a request (ADR 0131 decision
// 4): params name the action and carry the limit's "reason_code". The
// occurrence is handled; the next one is judged again.
const EventScheduleActionSkipped = "SCHEDULE_ACTION_SKIPPED"

// Limit is how far the whole server is available, as a schedule's order
// reads it: Limited while it is limited in any way (read-only, locked, or
// refusing growth), Locked while it is locked, and Code the code of the
// limit's notice.
type Limit struct {
	Limited bool
	Locked  bool
	Code    string
}

// Limits is what the automation reads of the server's limit: a schedule's
// order the limit would refuse as a request is skipped, since no request
// carries it.
type Limits interface {
	// PlatformLimit is the limit now.
	PlatformLimit() Limit
	// ScheduledReplicasGrow reports whether a replica order of replicas
	// for role raises the deployment's count.
	ScheduledReplicasGrow(deploymentID uint, role string, replicas int) (bool, error)
}

// WithLimits has the evaluator skip the schedule orders the server's limit
// refuses: a replica order that raises the count while the server is
// limited in any way, a wake while it is locked. Sleeping and lowering the
// count are carried out under any limit. Without limits nothing is
// skipped.
func (e *Evaluator) WithLimits(l Limits) *Evaluator {
	e.limits = l
	return e
}

// skipped is the code of the limit that refuses schedule s's order now, and
// false when it is carried out. A replica order whose effect cannot be read
// is carried out, and fails as it would.
func (e *Evaluator) skipped(s Schedule) (string, bool) {
	if e.limits == nil {
		return "", false
	}
	limit := e.limits.PlatformLimit()
	if !limit.Limited {
		return "", false
	}
	switch s.Action {
	case "replicas":
		grows, err := e.limits.ScheduledReplicasGrow(s.DeploymentID, s.Role, s.Replicas)
		if err != nil || !grows {
			return "", false
		}
	case "wake":
		if !limit.Locked {
			return "", false
		}
	default:
		return "", false
	}
	return limit.Code, true
}
