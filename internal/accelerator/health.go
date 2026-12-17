// Accelerator health: this file is the single vocabulary for it — the three
// levels, the stable finding codes an agent reports, the evidence it records
// for a finding and the vendor commands a person runs to recheck or act on it.
//
// The agent decides a card's level from vendor tool output and records the
// fields it decided on as evidence; the server derives the commands from the
// vendor, the code and the card's PCI address, and the client renders the
// human-readable explanation for the code in its own locale. Nothing here is
// prose meant for a person except the commands themselves.

package accelerator

import "strings"

// Levels. A card at HealthWarning stays schedulable but is used only after the
// cards at HealthOK; a card at HealthError is not scheduled.
const (
	HealthOK      = "OK"
	HealthWarning = "Warning"
	HealthError   = "Error"
)

// Finding codes, UPPER_SNAKE (ADR 0067). A card carries at most one code, the
// most severe finding; the evidence carries every field that contributed. An
// older agent sent them in lower_snake; the server folds them as a report
// arrives (proto.NormalizeGPUReport, through proto.NormalizeCode, which
// carries the compatibility marker of ADR 0122).
const (
	// HealthMemoryRepairPending: a memory row or page is marked for replacement
	// and the replacement takes effect at the next reset of the card.
	HealthMemoryRepairPending = "MEMORY_REPAIR_PENDING"
	// HealthMemoryUncorrectable: uncorrectable memory errors since the driver
	// last loaded or the card was last reset.
	HealthMemoryUncorrectable = "MEMORY_UNCORRECTABLE_ERRORS"
	// HealthMemoryRemapFailed: a memory row could not be replaced.
	HealthMemoryRemapFailed = "MEMORY_REMAP_FAILED"
	// HealthResetRequired, HealthRebootRequired and HealthPowerCycleRequired: the
	// driver reported an event whose stated recovery is a card reset, an
	// operating system reboot or a cold reboot respectively.
	HealthResetRequired      = "RESET_REQUIRED"
	HealthRebootRequired     = "REBOOT_REQUIRED"
	HealthPowerCycleRequired = "POWER_CYCLE_REQUIRED"
	// HealthVendorWarning and HealthVendorFault: the vendor tool's own health
	// verdict, used where the tool states a level rather than raw counters.
	HealthVendorWarning = "VENDOR_HEALTH_WARNING"
	HealthVendorFault   = "VENDOR_HEALTH_FAULT"
	// HealthMemoryErrorHistory is informational: lifetime counters show errors
	// that were already handled (pages retired, rows replaced). The card stays
	// at HealthOK.
	HealthMemoryErrorHistory = "MEMORY_ERROR_HISTORY"
	// HealthRuntimeUnusable: the card is listed and looks well, but the
	// vendor runtime cannot use it: NVIDIA could not create a CUDA context,
	// or Ascend could not create an ACL context. One card failing to
	// initialize can affect every card of a host (measured on zstone-164:
	// three bad cards, and cuInit returned 101 for all of them), so the
	// finding is recorded per card from trying each one rather than inferred
	// from any other.
	HealthRuntimeUnusable = "RUNTIME_UNUSABLE"
	// HealthDriverInitFailed: the card is present and bound to its vendor
	// driver, but the driver could not bring it up, so the vendor CLI does
	// not list it and nothing can use it. The driver's log says why (for
	// NVIDIA: "RmInitAdapter failed", often with "GPU may need to be
	// reset"). Nothing about the card is known beyond its PCI identity.
	HealthDriverInitFailed = "DRIVER_INIT_FAILED"
	// HealthProbeTimeout: the inventory timed out for a previously known card still on the PCI bus.
	HealthProbeTimeout = "GPU_PROBE_TIMEOUT"
	// HealthCLIUnanswered: the card is present and bound to its vendor
	// driver, but the vendor CLI did not answer at all this round (it
	// timed out, or it is not installed), so nothing is known about the
	// card beyond its PCI identity. The driver may be perfectly well —
	// this says only that we could not ask. The node carries the probe
	// error that explains why.
	HealthCLIUnanswered        = "VENDOR_CLI_UNANSWERED"
	HealthInventoryIncomplete  = "INVENTORY_INCOMPLETE"
	HealthInventoryInvalid     = "INVENTORY_IDENTITY_INVALID"
	HealthTelemetryUnavailable = "TELEMETRY_UNAVAILABLE"
	// HealthPCIeLinkDegraded: a PCIe link between the card and its root
	// port runs at fewer lanes, or (while the card is busy) a lower speed,
	// than both of its ends support. The card works, slower to load and to
	// move data, so it stays schedulable after the healthy ones.
	HealthPCIeLinkDegraded = "PCIE_LINK_DEGRADED"
	// HealthPCIeErrors: the PCIe devices between the card and its root port
	// reported new non-fatal (recovered) errors.
	HealthPCIeErrors = "PCIE_ERRORS"
	// HealthPCIeFatal: they reported new fatal errors, after which the link
	// has to be reset; the card cannot be relied on until it has been, and a
	// runtime check has passed on it since.
	HealthPCIeFatal = "PCIE_FATAL_ERRORS"
	// HealthNVLinkDown: fewer of the card's NVLinks are active than it has
	// had. The card works; work spread over it and its peers is slower, and
	// the topology the scheduler reads no longer groups it with them.
	HealthNVLinkDown = "NVLINK_DOWN"
)

// HealthLevel is the level a code puts a card at. An unknown code is treated as an
// error so that a newer agent's finding is never silently scheduled.
func HealthLevel(code string) string {
	switch code {
	case "", HealthMemoryErrorHistory:
		return HealthOK
	case HealthMemoryRepairPending, HealthVendorWarning, HealthPCIeLinkDegraded, HealthPCIeErrors, HealthNVLinkDown, HealthTelemetryUnavailable, HealthInventoryIncomplete, HealthProbeTimeout:
		return HealthWarning
	default:
		return HealthError
	}
}

// HealthSchedulable reports whether a card at this level may be scheduled.
func HealthSchedulable(status string) bool { return status != HealthError }

// HealthDegraded reports whether a schedulable card should be used only after the
// cards that are fully healthy.
func HealthDegraded(status string) bool { return status == HealthWarning }

// healthSeverity orders codes so a card reports its most severe finding. A
// code missing from here sorts below every other, so a new one can never
// win — TestEveryHealthCodeHasASeverity holds this.
//
// The order is "which one does an operator most need to read", not a scale
// of badness. So a finding that names a cause outranks one that names a
// symptom of it, and anything that makes a card unusable outranks every
// finding that leaves it schedulable.
var healthSeverity = map[string]int{
	// A timeout only says the inventory could not be read. Prefer a finding from a card reading.
	HealthProbeTimeout:         1,
	HealthInventoryIncomplete:  2,
	HealthMemoryErrorHistory:   3,
	HealthPCIeLinkDegraded:     4,
	HealthPCIeErrors:           5,
	HealthNVLinkDown:           6,
	HealthTelemetryUnavailable: 7,
	HealthVendorWarning:        8,
	HealthMemoryRepairPending:  9,
	// The runtime cannot use the card. It has to outrank every finding
	// above, which would otherwise leave the card looking schedulable, and
	// to yield to every finding below, which names why rather than that.
	HealthRuntimeUnusable: 10,
	// Causes the vendor tool names, each more specific than the symptom.
	HealthPCIeFatal:           11,
	HealthMemoryUncorrectable: 12,
	HealthMemoryRemapFailed:   13,
	HealthVendorFault:         14,
	HealthInventoryInvalid:    15,
	HealthResetRequired:       16,
	HealthRebootRequired:      17,
	HealthPowerCycleRequired:  18,
	// Nothing is known about the card: the tool did not answer, so it has
	// no finding to give. It yields to the one below, which names a cause.
	HealthCLIUnanswered: 19,
	// The vendor tool does not list the card at all, so none of its
	// findings about it can exist.
	HealthDriverInitFailed: 20,
}

// MostSevereHealth returns the most severe of the codes, or "" when there are none.
func MostSevereHealth(codes ...string) string {
	best := ""
	for _, code := range codes {
		if healthSeverity[code] > healthSeverity[best] {
			best = code
		}
	}
	return best
}

// HealthField is one value the agent read from the vendor tool, named exactly as the
// tool names it so a person can find it in the tool's own output.
type HealthField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// FormatHealthEvidence renders evidence as the text stored with the card: one
// "name=value" line per field. HealthField names never contain "=" or a newline;
// values never contain a newline (FormatHealthEvidence folds any into a space).
func FormatHealthEvidence(fields []HealthField) string {
	lines := make([]string, 0, len(fields))
	for _, f := range fields {
		value := strings.Join(strings.Fields(f.Value), " ")
		lines = append(lines, f.Name+"="+value)
	}
	return strings.Join(lines, "\n")
}

// ParseHealthEvidence reads text written by FormatHealthEvidence. Text from an agent that
// predates the evidence format is a free-form sentence (which may itself
// contain "=", e.g. "uncorrected volatile DRAM ECC=1; remapped rows pending");
// it comes back whole as a single field with no name so it can still be shown
// verbatim.
func ParseHealthEvidence(text string) []HealthField {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	fields := make([]HealthField, 0, len(lines))
	for _, line := range lines {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || !isHealthFieldName(name) {
			return []HealthField{{Value: text}}
		}
		fields = append(fields, HealthField{Name: name, Value: value})
	}
	return fields
}

// isHealthFieldName accepts the names FormatHealthEvidence writes: a vendor tool's
// query field ("remapped_rows.pending") or one of the labels npu-smi prints.
func isHealthFieldName(name string) bool {
	if name == "" {
		return false
	}
	if !strings.ContainsAny(name, " ;,") {
		return true
	}
	for _, known := range AscendHealthFieldNames {
		if name == known {
			return true
		}
	}
	return false
}

// HealthFieldValue returns the value of the named evidence field.
func HealthFieldValue(fields []HealthField, name string) string {
	for _, f := range fields {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}
