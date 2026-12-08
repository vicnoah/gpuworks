package sleep

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
)

func TestEligibleNamesTheReasonTheUserCanActOn(t *testing.T) {
	supported := deploy.SleepCaps{Supported: true, Levels: []string{"L1", "L2"}}
	for _, tc := range []struct {
		name string
		dep  Deployment
		want string
	}{
		{name: "sleepable vllm", dep: Deployment{Sleepable: true, Caps: supported}, want: ""},
		{name: "not enabled", dep: Deployment{Sleepable: false, Caps: supported}, want: CodeNotEnabled},
		{name: "engine unsupported", dep: Deployment{Sleepable: true, Caps: deploy.SleepCaps{Supported: false}}, want: CodeEngineUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Eligible(tc.dep); got != tc.want {
				t.Fatalf("Eligible = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeclarableAcceptsNonSleepableDeploymentsOnAnyEngine(t *testing.T) {
	if got := Declarable(Deployment{Sleepable: false}); got != "" {
		t.Fatalf("non-sleepable deployment on an engine without sleep refused: %q", got)
	}
	if got := Declarable(Deployment{Sleepable: true, Caps: deploy.SleepCaps{Supported: true}}); got != "" {
		t.Fatalf("sleepable deployment on a sleeping engine = %q", got)
	}
	if got := Declarable(Deployment{Sleepable: true, Caps: deploy.SleepCaps{Supported: false}}); got != CodeEngineUnsupported {
		t.Fatalf("sleepable on unsupported engine = %q", got)
	}
}

func TestAdmitWakeHandsBackTheSleepersOwnResidue(t *testing.T) {
	const giB = int64(1) << 30
	const residue = 3 * giB / 2
	// The only thing on the card is the sleeper itself: total − 0 − residue +
	// residue leaves the whole card, so a whole-card claim fits.
	card := GPUState{Index: 0, MemoryTotal: 24 * giB, SleepingBytes: residue}
	if v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 24 * giB, ResidueBytes: residue}}); !v.OK() {
		t.Fatalf("lone sleeper refused its own card: %+v", v.Shortfalls)
	}
	// An awake co-tenant took 20 GiB: the sleeper cannot have its 21.6 GiB back.
	card.AwakeBytes = 20 * giB
	card.Occupants = []string{"newcomer"}
	v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 216 * giB / 10, ResidueBytes: residue}})
	if v.OK() || len(v.Shortfalls) != 1 {
		t.Fatalf("wake admitted over an awake co-tenant: %+v", v)
	}
	s := v.Shortfalls[0]
	if s.GPUIndex != 0 || s.NeedBytes != 216*giB/10 || s.FreeBytes != 4*giB || len(s.Occupants) != 1 || s.Occupants[0] != "newcomer" {
		t.Fatalf("shortfall = %+v", s)
	}
	// A second sleeper's residue still counts against the card.
	card.AwakeBytes = 0
	card.SleepingBytes = 2 * residue
	card.Occupants = nil
	if v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 24 * giB, ResidueBytes: residue}}); v.OK() {
		t.Fatal("wake ignored another sleeper's residue")
	}
	if v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 24*giB - residue, ResidueBytes: residue}}); !v.OK() {
		t.Fatalf("wake refused despite room for the claim: %+v", v.Shortfalls)
	}
}

func TestAdmitWakeRefusesAClaimOnAnUndescribedGPU(t *testing.T) {
	v := AdmitWake([]GPUState{{Index: 0, MemoryTotal: 1 << 40}}, []Claim{{GPUIndex: 1, Bytes: 1}})
	if v.OK() || v.Shortfalls[0].GPUIndex != 1 || v.Shortfalls[0].FreeBytes != 0 {
		t.Fatalf("undescribed GPU verdict = %+v", v)
	}
}

func TestAdmitWakeSumsClaimsOnTheSameGPU(t *testing.T) {
	const giB = int64(1) << 30
	card := GPUState{Index: 0, MemoryTotal: 32 * giB, AwakeBytes: 17 * giB, SleepingBytes: 3 * giB}
	verdict := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 10 * giB, ResidueBytes: 3 * giB / 2}, {GPUIndex: 0, Bytes: 10 * giB, ResidueBytes: 3 * giB / 2}})
	if verdict.OK() || len(verdict.Shortfalls) != 1 {
		t.Fatalf("same-GPU claims were admitted or split: %+v", verdict)
	}
	shortfall := verdict.Shortfalls[0]
	if shortfall.NeedBytes != 20*giB || shortfall.FreeBytes != 15*giB {
		t.Fatalf("same-GPU shortfall = %+v", shortfall)
	}
}

func TestAdmitWakeRefusesACardHeldOutsideThePlatform(t *testing.T) {
	const giB = int64(1) << 30
	// The ledger says the card is free, but somebody outside the platform is
	// running on it: how much they use is unknown, so the wake is refused.
	card := GPUState{Index: 0, MemoryTotal: 48 * giB, SleepingBytes: giB, HeldOutside: true}
	v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 10 * giB, ResidueBytes: giB}})
	if v.OK() || len(v.Shortfalls) != 1 || !v.Shortfalls[0].HeldOutside || v.Shortfalls[0].NeedBytes != 10*giB {
		t.Fatalf("wake onto a card held outside the platform = %+v", v)
	}
	card.HeldOutside = false
	if v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Bytes: 10 * giB, ResidueBytes: giB}}); !v.OK() {
		t.Fatalf("free card refused: %+v", v)
	}
}

func TestEstimateResidueBytesFollowsModelSizeGraphsAndGroupSize(t *testing.T) {
	const giB = float64(1 << 30)
	for _, tc := range []struct {
		name   string
		params float64
		gpus   int
		want   float64 // GiB
	}{
		// Measured 995 MiB with CUDA graphs on one GPU; the estimate stays above it.
		{name: "0.5B one GPU", params: 0.5e9, gpus: 1, want: 1.25},
		{name: "8B one GPU", params: 8e9, gpus: 1, want: 1.5},
		{name: "70B TP2", params: 70e9, gpus: 2, want: 2.5},
		// Measured about 4 GB per GPU on 4×H200; the estimate is 3.5 GiB.
		{name: "284B TP4", params: 284e9, gpus: 4, want: 3.5},
		{name: "671B TP8 capped", params: 671e9, gpus: 8, want: 4},
		{name: "unknown size", params: 0, gpus: 4, want: 1.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := float64(EstimateResidueBytes(tc.params, tc.gpus)) / giB; got != tc.want {
				t.Fatalf("EstimateResidueBytes(%g, %d) = %.2f GiB, want %.2f", tc.params, tc.gpus, got, tc.want)
			}
		})
	}
}

func TestResidueBytesPrefersAMeasurement(t *testing.T) {
	if got := ResidueBytes(700*mib, 5*gib/4); got != 700*mib {
		t.Fatalf("measured residue = %d", got)
	}
	if got := ResidueBytes(0, 5*gib/4); got != 5*gib/4 {
		t.Fatalf("no measurement = %d, want the estimate", got)
	}
}

// The need is the pool plus the engine's own host memory, and it must leave
// the headroom an L1 sleep leaves. The first case is the K100_AI start the
// kernel killed (0.9 of 64 GiB on a 62.4 GiB host using 6.9 GiB); the second
// is the 0.25 share that ran on the same host.
func TestHostBackingNeed(t *testing.T) {
	const g = int64(1) << 30
	for _, tc := range []struct {
		name                   string
		pool, available, total int64
		need                   int64
		fits                   bool
	}{
		{"the killed start", 576 * g / 10, 555 * g / 10, 624 * g / 10, 656 * g / 10, false},
		{"a quarter of the card", 16 * g, 555 * g / 10, 624 * g / 10, 24 * g, true},
		{"exactly at the headroom", 43 * g, 55 * g, 62 * g, 51 * g, true},
		{"one byte past the headroom", 43*g + 1, 55 * g, 62 * g, 51*g + 1, false},
		{"a large host keeps 5%", 100 * g, 120 * g, 200 * g, 108 * g, true},
		{"a large host short of its 5%", 103 * g, 120 * g, 200 * g, 111 * g, false},
	} {
		need, fits := HostBackingNeed(tc.pool, tc.available, tc.total)
		if need != tc.need || fits != tc.fits {
			t.Errorf("%s: need=%d fits=%v, want %d %v", tc.name, need, fits, tc.need, tc.fits)
		}
	}
}

// A card short because other sleepers keep their residue on it, with nothing
// awake there, names those sleepers (GWKS-686): a refusal that names no
// occupant gave the operator nothing to act on. The instances being woken
// are not named, though they sleep on the card too.
func TestAdmitWakeNamesTheSleepersWhoseResidueIsInTheWay(t *testing.T) {
	const giB = int64(1) << 30
	card := GPUState{Index: 0, MemoryTotal: 24 * giB, SleepingBytes: giB + 6*giB + 2*giB, Sleepers: []Sleeper{
		{Instance: "waking-1", DeploymentID: 1},
		{Instance: "big-1", DeploymentID: 2},
		{Instance: "big-2", DeploymentID: 2},
	}}
	v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Instance: "waking-1", Bytes: 216 * giB / 10, ResidueBytes: giB}})
	if v.OK() || len(v.Shortfalls) != 1 {
		t.Fatalf("wake admitted over the other sleepers' residue: %+v", v)
	}
	s := v.Shortfalls[0]
	if len(s.Occupants) != 0 || len(s.SleeperDeployments) != 1 || s.SleeperDeployments[0] != 2 {
		t.Fatalf("shortfall names occupants %v and sleepers %v, want none and [2]", s.Occupants, s.SleeperDeployments)
	}
	if HeldBy(s.Occupants, []string{"big"}) != HeldBySleepers || CanYield(HeldBySleepers) || !CanYield(HeldByOccupants) || CanYield(HeldByUnknown) {
		t.Fatal("only awake occupants can be yielded")
	}
	// Once nothing else sleeps there, the card has room and nobody is named.
	card.SleepingBytes, card.Sleepers = giB, card.Sleepers[:1]
	if v := AdmitWake([]GPUState{card}, []Claim{{GPUIndex: 0, Instance: "waking-1", Bytes: 216 * giB / 10, ResidueBytes: giB}}); !v.OK() {
		t.Fatalf("lone sleeper refused: %+v", v.Shortfalls)
	}
}
