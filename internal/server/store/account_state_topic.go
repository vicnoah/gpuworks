package store

import (
	"strconv"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// AccountStateTopic is the bus topic of account state changes (ADR 0100
// decision 8): an account disabled, enabled, locked or unlocked, through the
// API or an extension's account operations, published after the write's
// commit. A write that changed nothing publishes nothing, and neither does a
// lock reaching its end: that is not written. The key names the tenant and
// the account; the reason is the account's state after the write.
//
// Read events with AccountStateChangeOf. Like every bus topic, a subscriber
// that falls behind gets each key's latest event only, so an event is a
// hint: a subscriber re-reads the account. Who changed what is not on the
// bus.
const AccountStateTopic = "account_state"

// AccountStateChange is one event of AccountStateTopic.
type AccountStateChange struct {
	Tenant TenantID
	UserID uint
	State  AccountState
}

// AccountStateChangeOf reads an AccountStateTopic event; ok is false for an
// event of another topic or one it cannot read.
func AccountStateChangeOf(ev bus.Event) (c AccountStateChange, ok bool) {
	if ev.Topic != AccountStateTopic {
		return AccountStateChange{}, false
	}
	tenant, user, found := strings.Cut(ev.Key, ":")
	if !found {
		return AccountStateChange{}, false
	}
	t, err1 := strconv.ParseUint(tenant, 10, 32)
	u, err2 := strconv.ParseUint(user, 10, 0)
	if err1 != nil || err2 != nil || t == 0 || u == 0 {
		return AccountStateChange{}, false
	}
	switch state := AccountState(ev.Reason); state {
	case AccountEnabled, AccountLocked, AccountDisabled:
		return AccountStateChange{Tenant: TenantID(t), UserID: uint(u), State: state}, true
	}
	return AccountStateChange{}, false
}

// publishAccountState announces an account's new state after its commit.
func (s *Store) publishAccountState(tenant TenantID, id uint, state AccountState) {
	if s.Bus == nil || id == 0 {
		return
	}
	s.Bus.Publish(bus.Event{Topic: AccountStateTopic,
		Key: strconv.FormatUint(uint64(tenant), 10) + ":" + strconv.FormatUint(uint64(id), 10), Reason: string(state)})
}
