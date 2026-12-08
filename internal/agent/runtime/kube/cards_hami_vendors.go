package kube

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// How HAMi serves each vendor's cards (ADR 0052, amendment of 2026-12-07).
//
// HAMi registers a node's cards in an annotation named after a word: the
// vendor (nvidia, amd), a configurable prefix (Hygon's dcu or hcu), or a
// model (Ascend's Ascend910B3). Ascend and Kunlunxin vXPU put the word after
// "register", the others before it. The word decides the vendor, and the
// vendor decides what a hold pod asks for, which annotation names the card,
// and what HAMi writes back. The formats are those of HAMi's pkg/device in
// v2.4.1 to v2.11.1 and of its vendor device plugins.

var (
	// hamiRegisterKey matches hami.io/node-<word>-register and
	// hami.io/node-register-<word>.
	hamiRegisterKey = regexp.MustCompile(`^hami\.io/node-(?:register-(.+)|(.+)-register)$`)
	// hamiHygonWord is a Hygon resource prefix as HAMi accepts it: lower case
	// letters and digits, containing "cu" (dcu, hcu).
	hamiHygonWord = regexp.MustCompile(`^[a-z0-9]*cu[a-z0-9]*$`)
)

// hamiRegistration is one of the node's HAMi card registrations.
type hamiRegistration struct {
	key  string // the annotation
	word string // what it names: nvidia, dcu, Ascend910B3, xpu, amd
}

// hamiRegistrations are the node's HAMi card registrations, sorted by key.
func hamiRegistrations(node kubeapi.Node) []hamiRegistration {
	var out []hamiRegistration
	for k := range node.Metadata.Annotations {
		if m := hamiRegisterKey.FindStringSubmatch(k); m != nil {
			word := m[1]
			if word == "" {
				word = m[2]
			}
			out = append(out, hamiRegistration{key: k, word: word})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

func hasHAMiRegistration(node kubeapi.Node) bool { return len(hamiRegistrations(node)) > 0 }

// hamiVendor is how HAMi serves one vendor's cards.
type hamiVendor struct {
	// uuidNames: HAMi names the cards by the UUIDs the node's probe lists
	// (NVIDIA's), so a card is matched by its name only, never by number.
	uuidNames bool
	// resource is the card resource a hold pod asks one of.
	resource func(word string) string
	// limits are what the hold pod asks for besides one card.
	limits func(word string) map[string]string
	// pins are the pod annotations that name the card, each set to HAMi's
	// ID for it.
	pins func(word string) []string
	// cores is what HAMi writes in an allocation's compute field for the
	// whole of card c, and unit how it reads; checkCores false when the
	// field is not a measure of the card (Ascend's templates write 0).
	checkCores bool
	cores      func(c hamiCard) int
	unit       string
	// refuse is why the node's registration cannot be borrowed through, ""
	// when it can.
	refuse func(word string, node kubeapi.Node, entries []hamiRegistered) string
}

var (
	hamiNVIDIA = &hamiVendor{
		uuidNames: true,
		resource:  func(string) string { return resNVIDIAGPU },
		limits: func(string) map[string]string {
			return map[string]string{resNVIDIACores: "100", resNVIDIAMemPct: "100"}
		},
		pins:       func(string) []string { return []string{annNVIDIAUseUUID} },
		checkCores: true, cores: func(hamiCard) int { return 100 }, unit: "%",
		refuse: func(_ string, _ kubeapi.Node, entries []hamiRegistered) string {
			for _, e := range entries {
				if e.Health && e.Mode != "" && e.Mode != "hami-core" {
					return fmt.Sprintf("HAMi registered card %s in %s mode, which the platform cannot borrow as a whole card", e.ID, e.Mode)
				}
			}
			return ""
		},
	}
	// Hygon: HAMi up to v2.10 names everything dcu; from v2.11 after a
	// configurable prefix (hcu by default). Compute is asked for in full:
	// from v2.11 it defaults to none, and the device plugin passes a card
	// through whole only at full compute and full memory.
	hamiHygon = &hamiVendor{
		resource: func(w string) string { return "hygon.com/" + w + "num" },
		limits: func(w string) map[string]string {
			return map[string]string{"hygon.com/" + w + "cores": "100"}
		},
		pins:       func(string) []string { return []string{"hygon.com/use-gpuuuid"} },
		checkCores: true, cores: func(hamiCard) int { return 100 }, unit: "%",
		refuse: func(string, kubeapi.Node, []hamiRegistered) string { return "" },
	}
	// Ascend: a request for the count alone is a whole card; HAMi reads no
	// memory as all of it (pkg/device/ascend/device.go, MemPercentagereq).
	hamiAscend = &hamiVendor{
		resource: func(w string) string { return "huawei.com/" + w },
		limits:   func(string) map[string]string { return nil },
		pins:     func(w string) []string { return []string{"hami.io/use-" + w + "-uuid"} },
		refuse: func(w string, node kubeapi.Node, entries []hamiRegistered) string {
			if strings.HasPrefix(w, "Ascend910C") {
				return fmt.Sprintf("HAMi serves %s cards as pairs of dies (its super-pod mode turns a request for one into two)", w)
			}
			if node.Metadata.Annotations["hami.io/enpu"] == "true" && node.Metadata.Annotations["hami-vnpu-core"] != "true" {
				return "HAMi serves this node's Ascend cards in ENPU mode only, one partition per container"
			}
			for _, e := range entries {
				if e.Health && e.Mode == "enpu" {
					return fmt.Sprintf("HAMi registered card %s in ENPU mode", e.ID)
				}
			}
			return ""
		},
	}
	// Kunlunxin vXPU: a request for the count alone is a whole card. HAMi
	// checks the card names only from v2.10; before, it may give another
	// card, which the check of the allocation HAMi wrote catches.
	hamiKunlunVXPU = &hamiVendor{
		resource: func(string) string { return "kunlunxin.com/vxpu" },
		limits:   func(string) map[string]string { return nil },
		pins:     func(string) []string { return []string{"hami.io/use-xpu-uuid", "baidu.com/use-gpuuuid"} },
		refuse:   func(string, kubeapi.Node, []hamiRegistered) string { return "" },
	}
	// AMD (HAMi v2.10 and later): a request for the count alone is a whole
	// card; an allocation's compute field counts compute units.
	hamiAMD = &hamiVendor{
		resource:   func(string) string { return "amd.com/gpu" },
		limits:     func(string) map[string]string { return nil },
		pins:       func(string) []string { return []string{"amd.com/use-gpu-uuid"} },
		checkCores: true, cores: func(c hamiCard) int { return c.devcore }, unit: " compute units",
		refuse: func(_ string, _ kubeapi.Node, entries []hamiRegistered) string {
			for _, e := range entries {
				switch e.Mode {
				case "spx", "dpx", "qpx", "cpx":
					return fmt.Sprintf("HAMi registered card %s as a %s compute partition, not a whole card", e.ID, e.Mode)
				}
			}
			return ""
		},
	}
)

// hamiVendorOf is the vendor a registration word names, nil when the
// platform does not borrow through it. A Hygon prefix counts only when the
// node advertises the resource it names, so another vendor's word that
// happens to contain "cu" is not taken for Hygon.
func hamiVendorOf(word string, capacity map[string]string) *hamiVendor {
	switch {
	case word == "nvidia":
		return hamiNVIDIA
	case word == "amd":
		return hamiAMD
	case word == "xpu":
		return hamiKunlunVXPU
	case strings.HasPrefix(word, "Ascend"):
		return hamiAscend
	case hamiHygonWord.MatchString(word):
		if _, ok := capacity[hamiHygon.resource(word)]; ok {
			return hamiHygon
		}
	}
	return nil
}

// hamiHygonResource is a Hygon card resource, hygon.com/<word>num.
var hamiHygonResource = regexp.MustCompile(`^hygon\.com/([a-z0-9]+)num$`)

// isHAMiCardResource is a resource one of the vendors HAMi borrows through
// counts cards by: what a hold pod through HAMi's scheduler asks one of.
func isHAMiCardResource(name string) bool {
	switch name {
	case hamiNVIDIA.resource(""), hamiAMD.resource(""), hamiKunlunVXPU.resource(""):
		return true
	}
	if m := hamiHygonResource.FindStringSubmatch(name); m != nil {
		return hamiHygonWord.MatchString(m[1])
	}
	return strings.HasPrefix(name, hamiAscend.resource("Ascend"))
}

// whole says whether an allocation is the whole of card c.
func (hv *hamiVendor) whole(d hamiDevice, c hamiCard) error {
	if d.memMiB != c.devmem {
		return fmt.Errorf("HAMi gave only %d of card %s's %d MiB of memory", d.memMiB, c.id, c.devmem)
	}
	if hv.checkCores && d.cores != hv.cores(c) {
		return fmt.Errorf("HAMi gave only %d%s of card %s's compute (all of it is %d%s)", d.cores, hv.unit, c.id, hv.cores(c), hv.unit)
	}
	return nil
}

// describe is what an allocation holds, as a holder's name shows it.
func (hv *hamiVendor) describe(d hamiDevice) string {
	detail := strconv.Itoa(d.memMiB) + " MiB"
	if hv == nil || hv.unit == "" || d.cores <= 0 {
		return detail
	}
	if hv.unit == "%" {
		return detail + fmt.Sprintf(", %d%% of the compute", d.cores)
	}
	return detail + fmt.Sprintf(", %d%s", d.cores, hv.unit)
}
