// Package clustergeneration decides whether this member's data has been
// superseded by a restore of its cluster. A restore writes a new, higher
// cluster generation (docs/adr/0137-membership-and-cluster-generation.md);
// a member that hears a higher generation for its own cluster from another
// member started from a data directory of before the restore, and refuses
// business for as long as its process runs.
//
// The package only compares and latches. Asking the other members, and
// answering them, is the caller's: it hands each answer and each question
// to Observe, and runs rounds of questions through Round.
package clustergeneration

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// AskTimeout bounds one question to one member. The answer is read from the
// member's memory, so it does not grow with the storage tier.
const AskTimeout = 2 * time.Second

// ErrSuperseded is what a superseded member's errors are: errors.Is finds it
// in a *SupersededError.
var ErrSuperseded = errors.New("this member's data is superseded by a restore of the cluster")

// Peer is a member to ask: Origin is its enrollment address, Key the member
// key its certificate must carry, Name how a verdict names it (its host).
type Peer struct {
	ID     uint64
	Origin string
	Key    string
	Name   string
}

// Answer is a member's generation for its cluster.
type Answer struct {
	ClusterID  string
	Generation uint64
}

// Ask asks peer for its generation, telling it this member's own.
type Ask func(ctx context.Context, peer Peer, mine uint64) (Answer, error)

// Supersession is what superseded this member: the member at Peer is at
// SupersedingGeneration, above this member's Generation, in ClusterID.
type Supersession struct {
	ClusterID             string
	Generation            uint64
	SupersedingGeneration uint64
	Peer                  string
	At                    time.Time
}

// SupersededError is the refusal of a superseded member. It is ErrSuperseded
// for errors.Is.
type SupersededError struct{ Supersession }

func (e *SupersededError) Error() string {
	return fmt.Sprintf("%s: member %s is at generation %d, this member at %d", ErrSuperseded.Error(), e.Peer, e.SupersedingGeneration, e.Generation)
}

func (e *SupersededError) Is(target error) bool { return target == ErrSuperseded }

// ProductError is the coded answer a superseded member gives.
func (e *SupersededError) ProductError() *messages.ProductError {
	return messages.NewProductError(messages.ErrorClusterDataSuperseded,
		fmt.Sprintf("this member's data is from before a restore of the cluster: member %s is at generation %d, this member at %d; remove its data directory and join it again", e.Peer, e.SupersedingGeneration, e.Generation),
		map[string]any{
			"generation":             strconv.FormatUint(e.Generation, 10),
			"superseding_generation": strconv.FormatUint(e.SupersedingGeneration, 10),
			"peer":                   e.Peer,
		})
}

// Watch is one member process's view of its cluster generation and whether
// it has been superseded. Its zero value is not usable; New builds one.
type Watch struct {
	clusterID string
	now       func() time.Time
	timeout   time.Duration
	// superseded is called once, when the member is found superseded.
	superseded func(Supersession)

	mu       sync.Mutex
	identity uint64
	stored   uint64
	read     bool
	verdict  *Supersession
	settled  bool
	round    chan struct{}
}

// New watches the member of clusterID whose identity records identity as
// its generation. superseded, when not nil, is told once when the member is
// found superseded.
func New(clusterID string, identity uint64, superseded func(Supersession)) *Watch {
	return &Watch{clusterID: clusterID, identity: identity, now: time.Now, timeout: AskTimeout, superseded: superseded}
}

// Generation is this member's generation: the higher of its identity's and
// the one its replicated database records, once that has been read.
func (w *Watch) Generation() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generationLocked()
}

func (w *Watch) generationLocked() uint64 {
	return max(w.identity, w.stored)
}

// StoredRead reports whether the replicated database's generation has been
// read in this process.
func (w *Watch) StoredRead() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.read
}

// NoteStored records the generation the replicated database records. Only a
// restore changes it, and no restore runs while the member does, so it is
// read once.
func (w *Watch) NoteStored(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stored, w.read = generation, true
}

// Observe compares what member peer said its cluster and generation are with
// this member's. It supersedes this member when the cluster is the same and
// the generation higher, and reports whether that happened now. Nothing is
// compared before the replicated database's generation is read: until then
// this member's own generation is not known. A verdict, once reached, stands.
func (w *Watch) Observe(peer, clusterID string, generation uint64) bool {
	w.mu.Lock()
	if w.verdict != nil || !w.read || clusterID != w.clusterID || generation <= w.generationLocked() {
		w.mu.Unlock()
		return false
	}
	verdict := Supersession{ClusterID: clusterID, Generation: w.generationLocked(), SupersedingGeneration: generation, Peer: peer, At: w.now().UTC()}
	w.verdict = &verdict
	tell := w.superseded
	w.mu.Unlock()
	if tell != nil {
		tell(verdict)
	}
	return true
}

// Err is this member's refusal once it is superseded, nil before.
func (w *Watch) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.verdict == nil {
		return nil
	}
	return &SupersededError{Supersession: *w.verdict}
}

// Settled reports whether a round of questions has finished in this process.
func (w *Watch) Settled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.settled
}

// Round asks every peer for its generation, all at once, each within the
// ask timeout, and hands every answer to Observe. At most one round runs at
// a time: a call while one runs returns that round's channel and starts
// nothing. The channel closes when the round has finished. The round does
// not end with ctx: its questions are bounded by the timeout, and a late
// answer still counts.
func (w *Watch) Round(ctx context.Context, peers []Peer, ask Ask) <-chan struct{} {
	w.mu.Lock()
	if w.round != nil {
		done := w.round
		w.mu.Unlock()
		return done
	}
	done := make(chan struct{})
	w.round = done
	mine := w.generationLocked()
	timeout := w.timeout
	w.mu.Unlock()
	go func() {
		var asked sync.WaitGroup
		for _, peer := range peers {
			asked.Go(func() {
				askCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
				defer cancel()
				answer, err := ask(askCtx, peer, mine)
				if err == nil {
					w.Observe(peer.Name, answer.ClusterID, answer.Generation)
				}
			})
		}
		asked.Wait()
		w.mu.Lock()
		w.settled, w.round = true, nil
		w.mu.Unlock()
		close(done)
	}()
	return done
}
