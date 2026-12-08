package accelerator

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCardSpecsAreTraceable holds every vendor's card specs to the rules a
// figure shown as a card's peak must meet: each figure is vouched for by a
// vendor document, the name was read off real hardware, and no precision is
// left unaccounted for, so an absent rate can only mean the card lacks it.
// TestCardSpecChecksCatchEachBrokenRule shows the checks bite, so this one
// is not vacuous while a vendor's table is short or empty.
func TestCardSpecsAreTraceable(t *testing.T) {
	today := time.Now().UTC().Format(time.DateOnly)
	for _, vendor := range vendorSpecs {
		for _, problem := range cardSpecTableProblems(vendor.cardSpecs, today) {
			t.Errorf("%s/%s", vendor.id, problem)
		}
	}
}

// cardSpecTableProblems lists the ways one vendor's table breaks the
// traceability rules, each prefixed with the card's name.
func cardSpecTableProblems(cards []CardSpec, today string) []string {
	var problems []string
	seen := map[string]bool{}
	for _, card := range cards {
		if seen[card.Name] {
			problems = append(problems, card.Name+": listed twice")
		}
		seen[card.Name] = true
		for _, problem := range cardSpecProblems(card, today) {
			problems = append(problems, card.Name+": "+problem)
		}
	}
	return problems
}

// cardSpecProblems lists the ways one card spec breaks the traceability
// rules; TestCardSpecsAreTraceable runs it over every definition.
func cardSpecProblems(card CardSpec, today string) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if card.Name == "" || NormalizeGPUName(card.Name) != card.Name {
		fail("name must be the stored form, got %q (stored as %q)", card.Name, NormalizeGPUName(card.Name))
	}
	if card.NameSeen == "" {
		fail("no record of the hardware the name was read off")
	}

	covered := map[SpecFact]bool{}
	for _, source := range card.Sources {
		u, err := url.Parse(source.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			fail("source URL %q is not an https address", source.URL)
		}
		if source.Title == "" || source.Version == "" {
			fail("source %s lacks a title or version", source.URL)
		}
		if d, err := time.Parse(time.DateOnly, source.Retrieved); err != nil || source.Retrieved > today {
			fail("source %s retrieved %q, want a past YYYY-MM-DD (%v, %v)", source.URL, source.Retrieved, d, err)
		}
		if len(source.Covers) == 0 {
			fail("source %s vouches for nothing", source.URL)
		}
		for _, fact := range source.Covers {
			covered[fact] = true
		}
	}
	need := func(fact SpecFact, why string) {
		if !covered[fact] {
			fail("%s, but no source covers %s", why, fact)
		}
	}

	stated := map[Precision]int{}
	for _, peak := range card.Peaks {
		stated[peak.Precision]++
		if peak.Stated <= 0 {
			fail("%s peak %v is not positive", peak.Precision, peak.Stated)
		}
	}
	for _, p := range card.Unsupported {
		stated[p]++
	}
	for _, p := range Precisions() {
		if stated[p] != 1 {
			fail("%s is stated %d times between Peaks and Unsupported, want once", p, stated[p])
		}
		delete(stated, p)
	}
	for p := range stated {
		fail("%q is not a precision", p)
	}
	if len(card.Peaks)+len(card.Unsupported) > 0 {
		need(FactCompute, "it states rates")
	}
	if card.MemoryBandwidthGBps < 0 {
		fail("negative memory bandwidth")
	}
	if card.MemoryBandwidthGBps > 0 {
		need(FactMemoryBandwidth, "it states a memory bandwidth")
	}
	for _, link := range card.Interconnects {
		if link.Kind != InterconnectNVLink && link.Kind != InterconnectPCIe {
			fail("unknown interconnect %q", link.Kind)
		}
		if link.GBps <= 0 {
			fail("%s bandwidth %v is not positive", link.Kind, link.GBps)
		}
		need(FactInterconnect(link.Kind), fmt.Sprintf("it states a %s bandwidth", link.Kind))
		need(FactInterconnectDirection(link.Kind), fmt.Sprintf("it says which direction its %s figure counts", link.Kind))
	}
	return problems
}

// fixtureCardSpec is a made-up card that meets every rule: the tests of the
// checks and of the lookup use it, so neither depends on what a vendor's
// table holds today.
func fixtureCardSpec() CardSpec {
	source := func(version string, facts ...SpecFact) SpecSource {
		return SpecSource{URL: "https://example.com/x100", Title: "X100 datasheet", Version: version, Retrieved: "2026-01-02", Covers: facts}
	}
	return CardSpec{
		Name: "X100 80GB",
		Peaks: []Peak{
			{Precision: PrecisionBF16, Stated: 1000, Sparse: true},
			{Precision: PrecisionFP16, Stated: 1000, Sparse: true},
			{Precision: PrecisionTF32, Stated: 250},
			{Precision: PrecisionFP32, Stated: 60},
		},
		Unsupported:         []Precision{PrecisionFP8, PrecisionINT8},
		MemoryBandwidthGBps: 3000,
		Interconnects: []Interconnect{
			{Kind: InterconnectNVLink, Generation: 4, GBps: 900, Bidirectional: true},
			{Kind: InterconnectPCIe, Generation: 5, GBps: 128, Bidirectional: true},
		},
		Sources: []SpecSource{
			source("table 1", FactCompute, FactMemoryBandwidth, FactInterconnect(InterconnectNVLink), FactInterconnect(InterconnectPCIe)),
			source("p. 12", FactInterconnectDirection(InterconnectPCIe)),
			source("p. 47", FactInterconnectDirection(InterconnectNVLink)),
		},
		NameSeen: "nvidia-smi -L on a test fixture",
	}
}

// TestCardSpecChecksCatchEachBrokenRule breaks the fixture one rule at a
// time and wants the problem that rule names, so the traceability
// test proves something about whatever the vendor tables hold.
func TestCardSpecChecksCatchEachBrokenRule(t *testing.T) {
	const today = "2026-12-02"
	if problems := cardSpecTableProblems([]CardSpec{fixtureCardSpec()}, today); len(problems) != 0 {
		t.Fatalf("the fixture breaks a rule: %v", problems)
	}
	dropFact := func(fact SpecFact) func(*CardSpec) {
		return func(c *CardSpec) {
			for i := range c.Sources {
				c.Sources[i].Covers = slices.DeleteFunc(c.Sources[i].Covers, func(f SpecFact) bool { return f == fact })
			}
		}
	}
	for _, tc := range []struct {
		name   string
		breaks func(*CardSpec)
		want   string
	}{
		{"brand word in the name", func(c *CardSpec) { c.Name = "NVIDIA X100 80GB" }, "name must be the stored form"},
		{"no NameSeen", func(c *CardSpec) { c.NameSeen = "" }, "no record of the hardware"},
		{"http source", func(c *CardSpec) { c.Sources[0].URL = "http://example.com/x100" }, "not an https address"},
		{"source without version", func(c *CardSpec) { c.Sources[0].Version = "" }, "lacks a title or version"},
		{"retrieved in the future", func(c *CardSpec) { c.Sources[0].Retrieved = "2026-12-03" }, "want a past YYYY-MM-DD"},
		{"source vouching for nothing", func(c *CardSpec) { c.Sources[1].Covers = nil }, "vouches for nothing"},
		{"precision left out", func(c *CardSpec) { c.Unsupported = c.Unsupported[:1] }, "int8 is stated 0 times"},
		{"precision twice", func(c *CardSpec) { c.Unsupported = append(c.Unsupported, PrecisionBF16) }, "bf16 is stated 2 times"},
		{"unknown precision", func(c *CardSpec) { c.Unsupported = append(c.Unsupported, "fp4") }, `"fp4" is not a precision`},
		{"zero peak", func(c *CardSpec) { c.Peaks[0].Stated = 0 }, "bf16 peak 0 is not positive"},
		{"negative memory bandwidth", func(c *CardSpec) { c.MemoryBandwidthGBps = -1 }, "negative memory bandwidth"},
		{"unknown link", func(c *CardSpec) { c.Interconnects[0].Kind = "infinity" }, `unknown interconnect "infinity"`},
		{"zero link bandwidth", func(c *CardSpec) { c.Interconnects[1].GBps = 0 }, "pcie bandwidth 0 is not positive"},
		{"compute unsourced", dropFact(FactCompute), "no source covers compute"},
		{"memory bandwidth unsourced", dropFact(FactMemoryBandwidth), "no source covers memory_bandwidth"},
		{"NVLink figure unsourced", dropFact(FactInterconnect(InterconnectNVLink)), "no source covers interconnect/nvlink"},
		{"PCIe figure unsourced", dropFact(FactInterconnect(InterconnectPCIe)), "no source covers interconnect/pcie"},
		// A source for the PCIe direction must not stand in for NVLink's.
		{"NVLink direction unsourced", dropFact(FactInterconnectDirection(InterconnectNVLink)), "no source covers interconnect_direction/nvlink"},
		{"PCIe direction unsourced", dropFact(FactInterconnectDirection(InterconnectPCIe)), "no source covers interconnect_direction/pcie"},
	} {
		card := fixtureCardSpec()
		tc.breaks(&card)
		problems := cardSpecTableProblems([]CardSpec{card}, today)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
			t.Errorf("%s: problems %q, want one containing %q", tc.name, problems, tc.want)
		}
	}
	if problems := cardSpecTableProblems([]CardSpec{fixtureCardSpec(), fixtureCardSpec()}, today); len(problems) != 1 || !strings.Contains(problems[0], "listed twice") {
		t.Errorf("a card listed twice: problems %q, want one naming it", problems)
	}
}

func TestCardSpecOfMatchesTheStoredNameExactly(t *testing.T) {
	vendor := vendorSpec{id: "spec-test", cardSpecs: []CardSpec{fixtureCardSpec()}}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"X100 80GB", true},
		{"  X100   80GB ", true},
		{"NVIDIA X100 80GB", true}, // the brand word the tool prints
		{"X100", false},
		{"X100 80GB PCIe", false},
		{"x100 80gb", false},
	} {
		got, ok := vendor.cardSpec(tc.name)
		if ok != tc.want || (ok && got.Name != "X100 80GB") {
			t.Errorf("cardSpec(%q) = %q, %v; want found=%v", tc.name, got.Name, ok, tc.want)
		}
	}
	if _, ok := CardSpecOf("no-such-vendor", "X100 80GB"); ok {
		t.Error("an unknown vendor found a card")
	}
}

func TestCardSpecOfReturnsACopy(t *testing.T) {
	vendor := vendorSpec{id: "spec-test", cardSpecs: []CardSpec{fixtureCardSpec()}}
	card, ok := vendor.cardSpec("X100 80GB")
	if !ok {
		t.Fatal("not found")
	}
	card.Peaks[0].Stated = -1
	card.Unsupported[0] = "changed"
	card.Interconnects[0].GBps = -1
	card.Sources[0].Covers[0] = "changed"
	again, _ := vendor.cardSpec("X100 80GB")
	if again.Peaks[0].Stated == -1 || again.Unsupported[0] == "changed" || again.Interconnects[0].GBps == -1 || again.Sources[0].Covers[0] == "changed" {
		t.Fatal("a caller's change reached the definition")
	}
}

func TestPeakDenseHalvesASparseFigure(t *testing.T) {
	if got := (Peak{Stated: 1979, Sparse: true}).Dense(); got != 989.5 {
		t.Errorf("sparse 1979 → dense %v, want 989.5", got)
	}
	if got := (Peak{Stated: 989.4}).Dense(); got != 989.4 {
		t.Errorf("dense 989.4 → %v, want unchanged", got)
	}
	card := CardSpec{Peaks: []Peak{{Precision: PrecisionBF16, Stated: 100, Sparse: true}}, Unsupported: []Precision{PrecisionFP8}}
	if got, ok := card.Peak(PrecisionBF16); !ok || got != 50 {
		t.Errorf("Peak(bf16) = %v, %v; want 50, true", got, ok)
	}
	if _, ok := card.Peak(PrecisionFP8); ok {
		t.Error("Peak(fp8) found a rate the card does not have")
	}
}

func TestOnlyIntegerPrecisionsCountOperations(t *testing.T) {
	for _, p := range Precisions() {
		if p.Integer() != (p == PrecisionINT8) {
			t.Errorf("%s.Integer() = %v", p, p.Integer())
		}
	}
	if !slices.Contains(Precisions(), DefaultPrecision) {
		t.Errorf("default precision %s is not one of %v", DefaultPrecision, Precisions())
	}
	shown := Precisions()
	shown[0] = "changed"
	if Precisions()[0] == "changed" {
		t.Error("a caller's change reached the shown order")
	}
}
