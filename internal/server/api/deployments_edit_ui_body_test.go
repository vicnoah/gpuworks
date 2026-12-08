package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// editFixturesDir holds what the deploy form's edit is tested against: the
// draft the server answers for a sleeping Ascend deployment (written here,
// from the real handler) and the body the form sends back for an edit of it
// (written by the last case of ui/tests/deployEditPage.test.tsx, from the
// real form). Each side checks the other's file, so neither can drift from
// what the other does.
const editFixturesDir = "../../../ui/tests/fixtures/edit"

// editFixturesEnv regenerates the draft fixture instead of comparing it.
const editFixturesEnv = "GPUWORKS_UPDATE_UI_FIXTURES"

// The draft of a sleeping Ascend deployment, as the edit form reads it.
func TestSleepingAscendDraftMatchesUIFixture(t *testing.T) {
	h, _, id := ascendSleepingFixture(t, "ui_fixture_draft")
	_, raw := getDraft(t, h, id)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(raw), "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	path := filepath.Join(editFixturesDir, "sleeping-ascend-draft.json")
	if os.Getenv(editFixturesEnv) != "" {
		if err := os.MkdirAll(editFixturesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("regenerated %s; rerun without %s", path, editFixturesEnv)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v; run with %s=1 to write it", err, editFixturesEnv)
	}
	if !bytes.Equal(want, pretty.Bytes()) {
		t.Fatalf("the draft the server answers is not the one the edit form is tested with; run with %s=1 and rerun the ui tests\nserver:\n%s", editFixturesEnv, pretty.Bytes())
	}
}

// The body the console's edit form sends for one change to a sleeping
// Ascend deployment (replicas 1 -> 2), taken byte for byte from the form's
// own test, is accepted: the dry run plans exactly that change and the edit
// writes it. GWKS-548 reported every edit of such a deployment refused; the
// form sends no key the request does not declare (a key it did not declare
// would be refused by name: TestEditRefusesAKeyTheRequestDoesNotTakeByName).
func TestTheEditFormsBodyForASleepingAscendDeploymentIsAccepted(t *testing.T) {
	h, st, id := ascendSleepingFixture(t, "ui_fixture_body")
	raw, err := os.ReadFile(filepath.Join(editFixturesDir, "sleeping-ascend-edit-body.json"))
	if err != nil {
		t.Fatal(err)
	}
	status, answer := putEdit(t, h, id, string(raw), true)
	if status != http.StatusOK {
		t.Fatalf("dry run of the form's body = %d %s", status, answer)
	}
	plan := decodePlan(t, answer)
	if len(plan.Changes) != 1 || plan.Changes[0].Field != "replicas" || plan.Changes[0].From != "1" || plan.Changes[0].To != "2" {
		t.Fatalf("the form's body planned %s, want replicas 1 -> 2 alone", answer)
	}
	status, answer = putEdit(t, h, id, string(raw), false)
	if status != http.StatusOK {
		t.Fatalf("edit with the form's body = %d %s", status, answer)
	}
	after, err := st.GetDeployment(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Replicas != 2 || after.DesiredSleep != 1 {
		t.Fatalf("after the edit replicas=%d sleep=%d, want 2 and still asleep", after.Replicas, after.DesiredSleep)
	}
}
