package dto

// SleepOrder is the answer to a sleep order: the level and pause mode it
// wrote, for an order that names instances (one replica, one PD role) which
// ones, and whether a request wakes what it put to sleep (false: held until
// someone wakes it).
type SleepOrder struct {
	Status    string   `json:"status"`
	Level     int      `json:"level"`
	Mode      string   `json:"mode"`
	Role      string   `json:"role,omitempty"`
	Instances []string `json:"instances,omitempty"`
	// WakeOnRequest: a request wakes what the order put to sleep.
	WakeOnRequest bool `json:"wake_on_request"`
	// HeldBack are the instances the order did not put to sleep because
	// their wake has not landed, each with the code and params a sleep of it
	// alone is refused with (SLEEP_WAKE_IN_FLIGHT); Instances then lists
	// those it did.
	HeldBack []SleepHeldBack `json:"held_back,omitempty"`
}

// SleepHeldBack is one instance a sleep order held back, and why.
type SleepHeldBack struct {
	Instance string `json:"instance"`
	ProductMessage
}

// WakeResult is the answer to a wake order. An order for one replica names
// it; a partial wake lists the sleepers it woke and those whose GPUs could not
// take them back.
type WakeResult struct {
	Status    string        `json:"status"`
	Instances []string      `json:"instances,omitempty"`
	Woken     []string      `json:"woken,omitempty"`
	Refused   []WakeRefusal `json:"refused,omitempty"`
}

// WakeRefusal is sleepers a node's GPUs cannot take back: the GPUs short, by
// how much in total, and who is awake on them. HeldOutside says a process
// outside the platform holds one of the GPUs, whose use the platform cannot
// see. A refused wake carries the same fields as its error params.
// Occupants names only the waking deployment's tenant's deployments;
// OtherTenants counts those of other tenants awake on the GPUs, sent only
// when there are any (ADR 0099 decision 7).
type WakeRefusal struct {
	Instances    []string `json:"instances"`
	Node         string   `json:"node"`
	GPUIndexes   []int    `json:"gpu_indexes"`
	ShortfallGiB string   `json:"shortfall_gib"`
	Occupants    []string `json:"occupants"`
	OtherTenants int      `json:"other_tenants,omitempty"`
	HeldOutside  bool     `json:"held_outside,omitempty"`
}

// SleepHoldRelease answers POST /deployments/{id}/wake-on-request: the asleep
// instances whose hold it lifted, so a request now wakes them; empty when none
// was held. Nothing is woken.
type SleepHoldRelease struct {
	Released []string `json:"released"`
}
