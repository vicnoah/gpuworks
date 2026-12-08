package auth

import (
	"bufio"
	"os"
	"regexp"
	"strings"
	"testing"
)

var actionName = regexp.MustCompile(`^[a-z][a-z_]*\.[a-z][a-z_]*$`)

// The action vocabulary is ADR 0101 decision 1's table: 82 actions, each named
// <resource>.<verb>, with the catalog scope only on the three catalog reads.
func TestActionVocabularyIsTheDecidedTable(t *testing.T) {
	all := AllActions()
	if len(all) != 82 {
		t.Fatalf("%d actions, want 82", len(all))
	}
	catalog := map[string]bool{}
	for _, a := range all {
		if !actionName.MatchString(a.Name()) {
			t.Errorf("%q is not <resource>.<verb>", a.Name())
		}
		if a.Scope() < ScopeTenant || a.Scope() > ScopePlatform || a.Level() < LevelMember || a.Level() > LevelAdmin {
			t.Errorf("%s has scope %v and level %v", a, a.Scope(), a.Level())
		}
		if a.Scope() == ScopeCatalog {
			catalog[a.Name()] = true
			if a.Level() != LevelMember {
				t.Errorf("catalog action %s is not a member's", a)
			}
		}
		if got, ok := ParseAction(a.Name()); !ok || got != a {
			t.Errorf("ParseAction(%q) = %v, %t", a.Name(), got, ok)
		}
	}
	if len(catalog) != 3 || !catalog["models.read"] || !catalog["images.read"] || !catalog["templates.read"] {
		t.Errorf("catalog actions %v, want models.read, images.read and templates.read", catalog)
	}
}

// Names only grow: every action ever shipped (testdata/action_vocabulary.golden)
// keeps its name, scope and level. A new action is appended to the golden.
func TestActionVocabularyNeverDropsOrChangesAnAction(t *testing.T) {
	f, err := os.Open("testdata/action_vocabulary.golden")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	seen := map[string]bool{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 3 {
			t.Fatalf("golden line %q", scan.Text())
		}
		a, ok := ParseAction(fields[0])
		if !ok {
			t.Errorf("%s left the vocabulary", fields[0])
			continue
		}
		if a.Scope().String() != fields[1] || a.Level().String() != fields[2] {
			t.Errorf("%s is %v %v, was %s %s", a, a.Scope(), a.Level(), fields[1], fields[2])
		}
		seen[fields[0]] = true
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	for _, a := range AllActions() {
		if !seen[a.Name()] {
			t.Errorf("%s is not in testdata/action_vocabulary.golden; append it", a)
		}
	}
}

// The audit-only names grant nothing: they are not actions.
func TestAuditOnlyNamesAreNotActions(t *testing.T) {
	for _, name := range AuditOnlyActions() {
		if !actionName.MatchString(name) {
			t.Errorf("%q is not <resource>.<verb>", name)
		}
		if a, ok := ParseAction(name); ok {
			t.Errorf("ParseAction(%q) = %v, want no action", name, a)
		}
	}
}

func TestTheZeroActionIsNoAction(t *testing.T) {
	var none Action
	if none.Valid() || none.Name() != "" || none.Scope() != 0 || none.Level() != 0 {
		t.Fatalf("zero action = %q %v %v valid=%t", none.Name(), none.Scope(), none.Level(), none.Valid())
	}
	if beyond := Action(len(actionVocabulary)); beyond.Valid() || beyond.Name() != "" {
		t.Fatalf("Action(%d) = %q valid=%t", len(actionVocabulary), beyond.Name(), beyond.Valid())
	}
	if _, ok := ParseAction(""); ok {
		t.Fatal(`ParseAction("") found an action`)
	}
}
