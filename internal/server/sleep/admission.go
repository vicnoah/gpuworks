package sleep

import "slices"

// GPUState is one GPU as the ledger sees it at the moment a wake is requested.
// AwakeBytes is what running, awake instances claim; SleepingBytes is the
// residue every sleeping instance on the card holds, the waking instance's own
// residue included. Occupants names the awake instances' deployments so a
// refusal can say who is in the way; Sleepers are the instances SleepingBytes
// is charged for, so a refusal can name the ones keeping memory there besides
// those being woken. HeldOutside is a card a process outside the platform
// holds: the ledger cannot see how much it uses. Occupants names only the
// waking deployment's tenant's deployments; OtherTenantOccupants holds the
// other tenants' awake deployments on the card, which a refusal counts and
// never names (ADR 0099 decision 7).
type GPUState struct {
	Index                int
	MemoryTotal          int64
	AwakeBytes           int64
	SleepingBytes        int64
	Occupants            []string
	OtherTenantOccupants []uint
	Sleepers             []Sleeper
	HeldOutside          bool
}

// Sleeper is one sleeping instance on a card and its deployment. A refusal
// names the deployment (Shortfall.Sleepers); the caller resolves the name for
// refusals only, so an admitted wake reads no deployment.
type Sleeper struct {
	Instance     string
	DeploymentID uint
}

// Claim is what one sleeping instance needs back on one GPU to run again: its
// whole-GPU utilization share or its memory limit plus reserve, exactly the
// figure the ledger charged for it while it was awake. ResidueBytes is what
// the ledger charges it on that GPU while it sleeps, handed back when it wakes.
// Instance is the sleeping instance, which a refusal does not name among the
// sleepers in the way.
type Claim struct {
	GPUIndex     int
	Instance     string
	Bytes        int64
	ResidueBytes int64
}

// Shortfall is one GPU on which the wake does not fit: too little memory left,
// or (HeldOutside) a process outside the platform holds the card. Occupants
// are the awake deployments on it; SleeperDeployments the other sleeping
// deployments whose residue it keeps, listed only when they keep some, and
// Sleepers their names, which the caller fills in for a refusal. The
// deployments of other tenants than the waking one are counted, not named:
// OtherTenantOccupants among the awake (GPUState.OtherTenantOccupants), and
// OtherTenantSleepers among the sleepers, filled in by the caller along with
// Sleepers.
type Shortfall struct {
	GPUIndex             int      `json:"gpu_index"`
	NeedBytes            int64    `json:"need_bytes"`
	FreeBytes            int64    `json:"free_bytes"`
	Occupants            []string `json:"occupants,omitempty"`
	OtherTenantOccupants []uint   `json:"-"`
	SleeperDeployments   []uint   `json:"-"`
	Sleepers             []string `json:"sleepers,omitempty"`
	OtherTenantSleepers  []uint   `json:"-"`
	HeldOutside          bool     `json:"held_outside,omitempty"`
}

// What keeps the memory a refused wake lacks, as its refusal says: awake
// occupants (stop or sleep them), other sleepers' residue (stop them), or
// nobody on the card the refusal can name - the room went to replicas woken
// before it in the same request, or the card was not described.
const (
	HeldByOccupants = "occupants"
	HeldBySleepers  = "sleepers"
	HeldByUnknown   = "unknown"
)

// HeldBy is what a refusal with this many occupants and sleepers, named or
// counted, says keeps the memory: occupants first, since stopping or sleeping
// them is what frees most.
func HeldBy(occupants, sleepers int) string {
	switch {
	case occupants > 0:
		return HeldByOccupants
	case sleepers > 0:
		return HeldBySleepers
	default:
		return HeldByUnknown
	}
}

// CanYield is whether a refusal held by heldBy offers yielding: awake
// occupants are on a short card, and only they give memory back by sleeping.
// Whether they can sleep is decided when yielding, not here.
func CanYield(heldBy string) bool { return heldBy == HeldByOccupants }

// Verdict is the outcome of a wake admission check.
type Verdict struct {
	Shortfalls []Shortfall
}

// OK reports whether the wake fits on every GPU it needs.
func (v Verdict) OK() bool { return len(v.Shortfalls) == 0 }

// AdmitWake decides whether a sleeping instance can reclaim its claims. On each
// GPU the instance needs, the memory available to it is the total less what
// awake instances hold and less what the other sleepers keep resident; its own
// residue is handed back because waking replaces it rather than adding to it.
//
// A claim on a GPU the caller did not describe is refused rather than assumed
// to fit: an incomplete snapshot is the case that would otherwise wake an
// instance onto a card someone else is using. So is a claim on a card a
// process outside the platform holds, whose use the ledger cannot see.
func AdmitWake(gpus []GPUState, claims []Claim) Verdict {
	byIndex := make(map[int]GPUState, len(gpus))
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	var verdict Verdict
	claimsByGPU := make(map[int]int64, len(claims))
	residueByGPU := make(map[int]int64, len(claims))
	waking := make(map[string]bool, len(claims))
	for _, claim := range claims {
		claimsByGPU[claim.GPUIndex] += claim.Bytes
		residueByGPU[claim.GPUIndex] += claim.ResidueBytes
		waking[claim.Instance] = true
	}
	for gpuIndex, need := range claimsByGPU {
		g, ok := byIndex[gpuIndex]
		if !ok {
			verdict.Shortfalls = append(verdict.Shortfalls, Shortfall{GPUIndex: gpuIndex, NeedBytes: need})
			continue
		}
		if g.HeldOutside {
			verdict.Shortfalls = append(verdict.Shortfalls, Shortfall{GPUIndex: g.Index, NeedBytes: need, HeldOutside: true})
			continue
		}
		// The ledger caps residue at what the card has left after awake claims,
		// so only the residue it actually charged can be handed back.
		own := residueByGPU[gpuIndex]
		if g.SleepingBytes < own {
			own = g.SleepingBytes
		}
		free := g.MemoryTotal - g.AwakeBytes - g.SleepingBytes + own
		if free < 0 {
			free = 0
		}
		if free < need {
			shortfall := Shortfall{GPUIndex: g.Index, NeedBytes: need, FreeBytes: free, Occupants: g.Occupants, OtherTenantOccupants: g.OtherTenantOccupants}
			if g.SleepingBytes > own {
				shortfall.SleeperDeployments = otherSleepers(g.Sleepers, waking)
			}
			verdict.Shortfalls = append(verdict.Shortfalls, shortfall)
		}
	}
	return verdict
}

// otherSleepers is the deployments of the sleepers not being woken, each
// listed once, in the order the card lists them.
func otherSleepers(sleepers []Sleeper, waking map[string]bool) []uint {
	var deployments []uint
	for _, s := range sleepers {
		if waking[s.Instance] || slices.Contains(deployments, s.DeploymentID) {
			continue
		}
		deployments = append(deployments, s.DeploymentID)
	}
	return deployments
}
