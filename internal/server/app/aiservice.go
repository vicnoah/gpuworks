package app

import (
	"context"
	"errors"
	"log/slog"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// aiService wires the AI helper to stored config + read-only data access. It is
// also the aihelper.ToolEnv implementation (aitools.go); the context it seeds
// each answer with is assembled in aicontext.go.
type aiService struct {
	outboundAllowPrivateHosts []string
	readPrivateHosts          func() []string
	store                     *store.Store
	obs                       *observability
	box                       *auth.Secretbox
	log                       *slog.Logger
	online                    func(string) bool
}

func newAIService(st *store.Store, obs *observability, box *auth.Secretbox, online func(string) bool) *aiService {
	return &aiService{store: st, obs: obs, box: box, online: online}
}

// Available reports whether an LLM endpoint is configured.
func (a *aiService) Available() bool { return a.store.HasAIConfig() }

// Ask answers one request: the task's seed, the thread so far, the model's
// tools available throughout (aitasks.go).
//
// An answer has no deadline of its own. Its rounds and tool calls are bounded
// by count (aihelper.DefaultMaxSteps), each LLM call by upstream silence
// (aihelper.StreamIdleTimeout), and the whole by the asker, whose going away
// cancels ctx: a slow model that keeps answering is let finish rather than
// cut after a fixed time. The calls are streamed even here, where nobody
// watches the deltas, because only a stream tells a slow answer from a stalled one.
func (a *aiService) Ask(ctx context.Context, req aihelper.AskRequest) (aihelper.Result, error) {
	q, err := a.prepare(req)
	if err != nil {
		return aihelper.Result{}, err
	}
	res, err := q.runner.RunMessagesStream(ctx, q.messages, aihelper.DefaultMaxSteps, aihelper.Observer{})
	a.logAnswer(req, res, err)
	return res, err
}

// AskStream is Ask streamed. Everything that can fail before the model is
// asked - no endpoint, an unknown subject - fails here, so the caller can
// still answer with a status code; after that every outcome is an event, and
// the channel closes after the done or error event. The run stops when ctx
// does, as when the reader goes away or presses stop; like Ask it has no
// deadline of its own.
func (a *aiService) AskStream(ctx context.Context, req aihelper.AskRequest) (<-chan aihelper.Event, error) {
	q, err := a.prepare(req)
	if err != nil {
		return nil, err
	}
	events := make(chan aihelper.Event, 64)
	send := func(e aihelper.Event) {
		select {
		case events <- e:
		case <-ctx.Done():
		}
	}
	go func() {
		defer close(events)
		res, err := q.runner.RunMessagesStream(ctx, q.messages, aihelper.DefaultMaxSteps, aihelper.Observer{
			Step: func(id int, s aihelper.Step, running bool) {
				send(aihelper.Event{Kind: aihelper.EventStep, StepID: id, Step: s, Running: running})
			},
			Text:      func(d string) { send(aihelper.Event{Kind: aihelper.EventText, Delta: d}) },
			Reasoning: func(d string) { send(aihelper.Event{Kind: aihelper.EventReasoning, Delta: d}) },
			Action: func(id int, act aihelper.Action) {
				send(aihelper.Event{Kind: aihelper.EventAction, StepID: id, Action: act})
			},
		})
		a.logAnswer(req, res, err)
		if err != nil {
			send(aihelper.Event{Kind: aihelper.EventError, Result: res, Err: err})
			return
		}
		send(aihelper.Event{Kind: aihelper.EventDone, Result: res})
	}()
	return events, nil
}

// logAnswer records what one answer cost, in the searchable server log: the
// figures that say whether the assistant is fast enough, without a new store.
func (a *aiService) logAnswer(req aihelper.AskRequest, res aihelper.Result, err error) {
	if a.log == nil {
		return
	}
	attrs := []any{"task", req.Task, "mode", string(req.Mode), "confirmed_changes", len(req.Confirmed), "first_text_ms", res.FirstTextMS, "total_ms", res.TotalMS, "llm_calls", res.Calls, "tool_calls", len(res.Steps),
		"prompt_tokens", res.Usage.PromptTokens, "completion_tokens", res.Usage.CompletionTokens, "held_changes", len(res.Pending)}
	switch {
	case errors.Is(err, context.Canceled):
		// The asker stopped it or went away: not a failure of the service.
		a.log.Info("ai answer canceled", attrs...)
		return
	case errors.Is(err, aihelper.ErrStreamStalled):
		a.log.Warn("ai answer stalled", append(attrs, "err", err)...)
		return
	case err != nil:
		a.log.Warn("ai answer failed", append(attrs, "err", err)...)
		return
	}
	a.log.Info("ai answer", attrs...)
}

// InstanceFindings is the known failures a failed instance shows: the causes
// its agent reported with the failure, or, for an agent that predates them,
// what the known-failure table finds in its logs. It needs no LLM, so it is
// what the UI shows first - and all it shows when no endpoint is configured.
func (a *aiService) InstanceFindings(instanceUUID string) ([]aihelper.Finding, error) {
	in, err := a.store.InstanceByUUID(instanceUUID)
	if err != nil {
		return nil, err
	}
	if failure := in.Failure(); failure != nil {
		return aihelper.Findings(failure, nil), nil
	}
	logs, err := a.seedLogs(instanceUUID)
	if err != nil {
		return nil, err
	}
	return aihelper.Findings(nil, findingLines(in.Message, logs)), nil
}

// ModelFit is the estimator's fit of a model on the online fleet.
func (a *aiService) ModelFit(modelID uint) (aihelper.Fit, error) {
	m, err := a.store.GetModel(modelID)
	if err != nil {
		return aihelper.Fit{}, err
	}
	groups, err := a.store.OnlineGPUGroups()
	if err != nil {
		return aihelper.Fit{}, err
	}
	layouts, err := a.store.NodeCardLayouts(fitSample(groups))
	if err != nil {
		return aihelper.Fit{}, err
	}
	return fleetFit(m, groups, layouts), nil
}

type staticAIErr string

func (e staticAIErr) Error() string { return string(e) }

const errNoAI = staticAIErr("no AI endpoint configured")
