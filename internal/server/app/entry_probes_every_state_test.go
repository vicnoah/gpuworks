//go:build linux && dqlite

package app

import (
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The entry probes and the static assets in every member state a cluster
// event can put a member in. What a member answers on these paths depends
// only on its own state, which member_chain_contract_table_test.go lists cell
// by cell; this file is the other half, the states each event passes through
// on the members that still answer. A member whose process is down answers
// nothing, so an event's column holds the states of the members still running
// and of a member coming back.
//
// The mapping, by event. A member that restarts comes back closed, with no
// business generation, until its first proof (ADR 0109). A storage stall or
// a lost majority runs the proof out: the margin, the grace window and the
// lapse, and a generation withdrawn when the window ends (decision 9). Until
// an election ends, the members that do not lead keep the old leader's id
// while their probes of its route fail.
//
//	E1   steady state                              leader, follower
//	E2   kill/stop/restart a follower              + leader unknown, no generation
//	E2r  the same, the member relaying agents      as E2
//	E3   kill/stop the leader                      as E2, + route down
//	E3r  the same, agents on the leader            as E3
//	E4   unplanned leader change (stall)           + leader unknown, proof margin, grace, leader in grace, proof lapsed, no generation
//	E4s  the same leader re-elected after expiry   as E4
//	E4t  planned transfer (lead)                   leader, follower, leader unknown
//	E5   VIP moves                                 leader, follower
//	E5b  entry backend flaps                       leader, follower (the entry, not the member, changes)
//	E6   a follower's member route to the leader cut   + route down
//	E6m  a follower cut off from both peers        as E4, + route down
//	E6l  the leader cut off from both peers        as E6m
//	E6a  one pair of members cut off               as E6m
//	E6g  leader cut off from the agents            leader, follower
//	E7   one member's storage stalls               as E4
//	E7x  all members' storage stalls               as E4
//	E8   the leader's disk fills (exit 75)         as E4
//	E8f  a follower's disk fills                   as E8
//	E9   two members down, then back               as E6m
//	E9s  all down, staggered start                 as E4
//	E10  rolling upgrade, same schema              as E3 (each member restarts; lead moves the leader)
//	E10m upgrade with migrations                   as E4 and E3, + blocked by the upgrade, window, reopening
//	E10x the replaced member does not come back    as E10m
//	E11  remove or replace a member                as E3
//	E12  install, join, grow to three              as E2 (a joining member is closed until its proof)
//	E13  a member's wall clock jumps               leader, follower, clock too far off
//	E14  only the database helper is killed        as E3 (the member exits and restarts, ADR 0109 decision 6)
//	E15  a member starved of CPU                   as E4
//	E16  agent network flaps                       leader, follower
//	E17  credentials rotate                        leader, follower
//	E17c a member certificate expires              as E6m, + certificate expired (its route fails first, ADR 0119)
//	E18  restore from a backup                     as E2
//
// The probes, by matrix row: P1 GET /healthz, P2 GET /api/v1/readyz, P3 the
// authenticated GET /api/v1/healthz (with and without gzip), P4 the upgrade
// progress document, P5 the install script, an agent download and a console
// page.

var (
	entryStatesOpen       = []string{stateLeader, stateFollower}
	entryStatesElection   = append(slices.Clone(entryStatesOpen), stateLeaderUnknown)
	entryStatesRestart    = append(slices.Clone(entryStatesElection), stateNoGeneration)
	entryStatesLeaderGone = append(slices.Clone(entryStatesRestart), stateForwardUnreachable)
	entryStatesStall      = append(slices.Clone(entryStatesRestart), stateProofHeadroom, stateProofGrace, stateLeaderInGrace, stateProofLapsed)
	entryStatesCut        = append(slices.Clone(entryStatesStall), stateForwardUnreachable)
)

func entryStates(groups ...[]string) []string {
	var states []string
	for _, group := range groups {
		for _, state := range group {
			if !slices.Contains(states, state) {
				states = append(states, state)
			}
		}
	}
	return states
}

// entryEventStates is the mapping above.
var entryEventStates = map[string][]string{
	"E1":   entryStatesOpen,
	"E2":   entryStatesRestart,
	"E2r":  entryStatesRestart,
	"E3":   entryStatesLeaderGone,
	"E3r":  entryStatesLeaderGone,
	"E4":   entryStatesStall,
	"E4s":  entryStatesStall,
	"E4t":  entryStatesElection,
	"E5":   entryStatesOpen,
	"E5b":  entryStatesOpen,
	"E6":   entryStates(entryStatesOpen, []string{stateForwardUnreachable}),
	"E6m":  entryStatesCut,
	"E6l":  entryStatesCut,
	"E6a":  entryStatesCut,
	"E6g":  entryStatesOpen,
	"E7":   entryStatesStall,
	"E7x":  entryStatesStall,
	"E8":   entryStatesStall,
	"E8f":  entryStatesStall,
	"E9":   entryStatesCut,
	"E9s":  entryStatesStall,
	"E10":  entryStatesLeaderGone,
	"E10m": entryStates(entryStatesStall, entryStatesLeaderGone, []string{stateUpgradeBlocked, stateClusterUpgrade, stateUpgradeReopening}),
	"E10x": entryStates(entryStatesStall, entryStatesLeaderGone, []string{stateClusterUpgrade}),
	"E11":  entryStatesLeaderGone,
	"E12":  entryStatesRestart,
	"E13":  entryStates(entryStatesOpen, []string{stateClockSkew}),
	"E14":  entryStatesLeaderGone,
	"E15":  entryStatesStall,
	"E16":  entryStatesOpen,
	"E17":  entryStatesOpen,
	"E17c": entryStates(entryStatesCut, []string{stateCertificateExpired}),
	"E18":  entryStatesRestart,
}

// entryProbes are the matrix rows and the path classes each one is.
var entryProbes = map[string][]string{
	"P1": {"public healthz"},
	"P2": {"readyz"},
	"P3": {"member healthz", "member healthz, gzip"},
	"P4": {"upgrade progress"},
	"P5": {"install script", "agent download", "console page"},
}

// entryCells is every event x probe this test answers for. E10m passes
// through ADR 0109 decision 13's states besides the window: the remaining
// member whose renewals only migrating peers block, and a member reopening
// after the migration; both answer as the window does.
var entryCells = map[string][]string{
	"E1": {"P4", "P5"}, "E2": {"P1", "P3", "P4", "P5"}, "E2r": {"P1", "P3", "P4", "P5"}, "E3": {"P1", "P3", "P4", "P5"},
	"E3r": {"P1", "P3", "P4", "P5"}, "E4": {"P1", "P3", "P4", "P5"}, "E4s": {"P1", "P3", "P4", "P5"}, "E4t": {"P1", "P3", "P4", "P5"},
	"E5": {"P1", "P3", "P4", "P5"}, "E5b": {"P1", "P3", "P4", "P5"}, "E6": {"P3", "P4", "P5"}, "E6m": {"P1", "P3", "P4", "P5"},
	"E6l": {"P1", "P3", "P4", "P5"}, "E6a": {"P1", "P3", "P4", "P5"}, "E6g": {"P1", "P3", "P4", "P5"}, "E7": {"P1", "P3", "P4", "P5"},
	"E7x": {"P1", "P3", "P4", "P5"}, "E8": {"P1", "P3", "P4", "P5"}, "E8f": {"P1", "P3", "P4", "P5"}, "E9": {"P1", "P3", "P4", "P5"},
	"E9s": {"P1", "P3", "P4", "P5"}, "E10": {"P1", "P3", "P4", "P5"}, "E10m": {"P1", "P3", "P4", "P5"}, "E10x": {"P1", "P3", "P4", "P5"},
	"E11": {"P1", "P3", "P4", "P5"}, "E12": {"P1", "P3", "P4", "P5"}, "E13": {"P1", "P3", "P4", "P5"}, "E14": {"P1", "P3", "P4", "P5"},
	"E15": {"P1", "P3", "P4", "P5"}, "E16": {"P1", "P3", "P4", "P5"}, "E17": {"P1", "P3", "P4", "P5"}, "E17c": {"P1", "P2", "P4", "P5"},
	"E18": {"P1", "P3", "P4", "P5"},
}

// entryOpenCells are the event x probe cells the contract does not answer
// for yet, with the ticket or ADR whose change closes them. It must name
// exactly the cells one of whose state x path pairs is a gap, so a change
// that moves a pair into the table moves its cells out of here.
var entryOpenCells = map[string]string{}

// entryClosedStates are the chain states whose business is closed at the
// gate, as ADR 0109 decision 4 lists them for probe_member on a closed
// member: no business generation; a proof that does not admit, the grace
// window of decision 9 included; a cluster upgrade window, and the two
// states decision 13 answers as the window does.
var entryClosedStates = []string{stateNoGeneration, stateProofLapsed, stateProofGrace, stateClusterUpgrade, stateUpgradeBlocked, stateUpgradeReopening}

// checkMemberProbeAnswers holds the table's P3 cells to ADR 0109 decision 4:
// probe_member answers with the member's summary while business is open at
// the gate, and with the gate's closed refusal while it is closed: the same
// answer readyz gives at that moment, with or without gzip. A closed state is
// the one whose liveness the gate answers from the build, so a table change
// that opens or closes a state moves it here as well.
func checkMemberProbeAnswers(t *testing.T) {
	t.Helper()
	for _, state := range chainStates {
		cells := chainExpectations[state]
		closed := reflect.DeepEqual(cells["public healthz"], liveClosed)
		if listed := slices.Contains(entryClosedStates, state); closed != listed {
			t.Errorf("%s: the gate answers liveness from the build: %t; ADR 0109 decision 4 lists it as closed: %t", state, closed, listed)
		}
		readyz, ok := cells["readyz"]
		if !ok {
			t.Errorf("%s has no readyz cell", state)
		}
		business, ok := cells["business read"]
		if !ok {
			t.Errorf("%s has no business read cell", state)
		}
		for _, path := range entryProbes["P3"] {
			want, ok := cells[path]
			switch {
			case !ok:
				t.Errorf("%s has no %s cell", state, path)
			// The same answer as readyz and as a business request, and that
			// answer a refusal with its code, so readyz drifting to 200 in a
			// closed state does not carry member healthz with it.
			case closed && (!reflect.DeepEqual(want, readyz) || !reflect.DeepEqual(want, business) || want.status != http.StatusServiceUnavailable || want.refusal == ""):
				t.Errorf("%s x %s: a closed member answers probe_member with its closed refusal, as readyz and business do (%+v); the table has %+v", state, path, readyz, want)
			case !closed && (want.status != http.StatusOK || want.fields["live"] != true):
				t.Errorf("%s x %s: a member whose business is open answers probe_member with its summary; the table has %+v", state, path, want)
			}
		}
	}
}

// entryGap names the open work a cell waits for when one of its states has
// no table cell for one of its paths, and "" when every state has one.
func entryGap(states, paths []string) string {
	var tickets []string
	for _, state := range states {
		for _, path := range paths {
			if _, ok := chainExpectations[state][path]; ok {
				continue
			}
			for _, gap := range chainGaps {
				if gap.state == state && gap.path == path && !slices.Contains(tickets, gap.ticket) {
					tickets = append(tickets, gap.ticket)
				}
			}
		}
	}
	sort.Strings(tickets)
	return strings.Join(tickets, ", ")
}

// Each event x probe is closed by the outer chain contract: every member
// state the event passes through has a table cell for every path of the
// probe, and TestMemberOuterChainContract checks each such cell through the
// real chain (its subtests <state>/paths/<path>). The answers are asserted
// there once; this test holds the events to them. A cell that waits for open
// work is listed in entryOpenCells and closes when that work moves its pairs
// into the table.
//
//	CGO_ENABLED=0 go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestEntryProbesAnswerInEveryMemberState$' -v
func TestEntryProbesAnswerInEveryMemberState(t *testing.T) {
	checkMemberProbeAnswers(t)
	events := make([]string, 0, len(entryCells))
	for event := range entryCells {
		events = append(events, event)
	}
	sort.Strings(events)
	open := map[string]string{}
	for _, event := range events {
		states, ok := entryEventStates[event]
		if !ok || len(states) == 0 {
			t.Errorf("event %s has no member states", event)
			continue
		}
		for _, state := range states {
			if !slices.Contains(chainStates, state) {
				t.Errorf("event %s: %q is not a chain state", event, state)
			}
		}
		for _, probe := range entryCells[event] {
			cell := event + "/" + probe
			paths, ok := entryProbes[probe]
			if !ok {
				t.Errorf("%s: no paths for %s", cell, probe)
				continue
			}
			for _, path := range paths {
				if !slices.ContainsFunc(chainPaths, func(p chainPath) bool { return p.name == path }) {
					t.Errorf("%s: %q is not a chain path", cell, path)
				}
			}
			if ticket := entryGap(states, paths); ticket != "" {
				open[cell] = ticket
				continue
			}
			t.Logf("%s closed by TestMemberOuterChainContract on %s", cell, strings.Join(states, "; "))
			// Which of those states answer P3 with the closed refusal; the
			// rule itself is checkMemberProbeAnswers.
			if probe == "P3" {
				if closed := slices.DeleteFunc(slices.Clone(states), func(s string) bool { return !slices.Contains(entryClosedStates, s) }); len(closed) != 0 {
					t.Logf("%s: closed refusal on %s (ADR 0109 decision 4, probe_member on a closed member)", cell, strings.Join(closed, "; "))
				}
			}
		}
	}
	for cell, ticket := range open {
		if entryOpenCells[cell] != ticket {
			t.Errorf("%s waits for %s; entryOpenCells says %q", cell, ticket, entryOpenCells[cell])
		}
	}
	for cell := range entryOpenCells {
		if _, ok := open[cell]; !ok {
			t.Errorf("%s is listed as open, but the contract answers every pair of it", cell)
		}
	}
	for event := range entryEventStates {
		if _, ok := entryCells[event]; !ok {
			t.Errorf("event %s is mapped but has no cells", event)
		}
	}
}
