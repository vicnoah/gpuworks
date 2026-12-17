package store

import (
	"errors"
	"reflect"
	"testing"
	"unsafe"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// A cluster member assembles a new business generation on the store its
// withdrawn generation used. The successor's modules register the same
// holder source and must not be refused, and the old guard must be gone.
func TestReleaseNodeAdmissionLetsTheNextGenerationRegisterAgain(t *testing.T) {
	s := newTestStore(t)
	refused := messages.NewProductError("TEST_FLEET_FULL", "fleet is full", nil)
	s.AddNodeEnrollmentGuard(func(FleetCapacity) *messages.ProductError { return refused })
	if err := s.AddSchedulingHolder(newSetHolder("plugins", "")); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSchedulingHolder(newSetHolder("plugins", "")); !errors.Is(err, ErrHolderConflict) {
		t.Fatalf("second holder with the same source = %v, want ErrHolderConflict", err)
	}
	if err := s.CheckNodeEnrollment(); !errors.Is(err, ErrNodeEnrollmentRefused) {
		t.Fatalf("enrollment with the guard registered = %v, want a refusal", err)
	}

	s.ReleaseNodeAdmission()

	if err := s.CheckNodeEnrollment(); err != nil {
		t.Fatalf("enrollment after release = %v, want the withdrawn guard gone", err)
	}
	if err := s.AddSchedulingHolder(newSetHolder("plugins", "")); err != nil {
		t.Fatalf("holder after release = %v, want the next generation accepted", err)
	}
	if got := len(s.admission.schedulingHolders()); got != 1 {
		t.Fatalf("%d holders after release and one registration, want 1", got)
	}
}

// The card holders are released with the rest: the withdrawn generation's
// card holder stops answering for cards, and the successor's card holder
// with the same source is accepted (GWKS-743).
func TestReleaseNodeAdmissionForgetsTheCardHolders(t *testing.T) {
	s := newTestStore(t)
	old := newSetCardHolder("cap", "TEST_CARD_HELD")
	old.set(card3f, true)
	if err := s.AddCardSchedulingHolder(old); err != nil {
		t.Fatal(err)
	}
	facts := CardHoldFacts{NodeID: 1, Ident: card3f, Index: 0}
	if src, hold := s.CardHoldFor(facts); src != "cap" || !hold.Held() {
		t.Fatalf("CardHoldFor before release = %q, %+v; want the registered holder to hold the card", src, hold)
	}

	s.ReleaseNodeAdmission()

	if src, hold := s.CardHoldFor(facts); src != SchedulingBySelf || hold.Held() {
		t.Fatalf("CardHoldFor after release = %q, %+v; want the withdrawn holder gone", src, hold)
	}
	next := newSetCardHolder("cap", "TEST_CARD_HELD")
	if err := s.AddCardSchedulingHolder(next); err != nil {
		t.Fatalf("card holder after release = %v, want the next generation accepted", err)
	}
	if got := len(s.admission.cardSchedulingHolders()); got != 1 {
		t.Fatalf("%d card holders after release and one registration, want 1", got)
	}
	if src, hold := s.CardHoldFor(facts); src != SchedulingBySelf || hold.Held() {
		t.Fatalf("CardHoldFor with the successor holding nothing = %q, %+v; want none", src, hold)
	}
}

// TestNodeAdmissionReleasesEveryRegistry registers one of every kind
// nodeAdmission keeps and checks that ReleaseNodeAdmission leaves each
// registry empty. A registry added to nodeAdmission must be listed in
// nodeAdmissionRegistries with how to register on it, and is then released
// or this test fails (GWKS-743: the card holders were added beside the
// guards and the node holders, and the release missed them).
func TestNodeAdmissionReleasesEveryRegistry(t *testing.T) {
	s := newTestStore(t)
	admission := reflect.ValueOf(&s.admission).Elem()
	typ := admission.Type()
	seen := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		seen[name] = true
		register, registry := nodeAdmissionRegistries[name]
		if !registry && notNodeAdmissionRegistries[name] == "" {
			t.Errorf("nodeAdmission.%s is not classified: if extensions register on it, release it in ReleaseNodeAdmission and list it in nodeAdmissionRegistries; otherwise say why in notNodeAdmissionRegistries", name)
			continue
		}
		if !registry {
			continue
		}
		register(t, s)
		if n := registryLen(t, admission, i); n == 0 {
			t.Errorf("nodeAdmission.%s is empty after registering on it: its registrar in nodeAdmissionRegistries does not reach it", name)
		}
	}
	for name := range nodeAdmissionRegistries {
		if !seen[name] {
			t.Errorf("nodeAdmissionRegistries lists %s, which nodeAdmission no longer has", name)
		}
	}
	for name := range notNodeAdmissionRegistries {
		if !seen[name] {
			t.Errorf("notNodeAdmissionRegistries lists %s, which nodeAdmission no longer has", name)
		}
	}

	s.ReleaseNodeAdmission()

	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if _, registry := nodeAdmissionRegistries[name]; !registry {
			continue
		}
		if n := registryLen(t, admission, i); n != 0 {
			t.Errorf("nodeAdmission.%s keeps %d registration(s) after ReleaseNodeAdmission: a withdrawn generation's module would keep answering", name, n)
		}
	}
}

// nodeAdmissionRegistries are the registries extensions add to, each with a
// registration on it.
var nodeAdmissionRegistries = map[string]func(*testing.T, *Store){
	"guards": func(_ *testing.T, s *Store) {
		s.AddNodeEnrollmentGuard(func(FleetCapacity) *messages.ProductError { return nil })
	},
	"holders": func(t *testing.T, s *Store) {
		if err := s.AddSchedulingHolder(newSetHolder("plugins", "")); err != nil {
			t.Fatal(err)
		}
	},
	"cardHolders": func(t *testing.T, s *Store) {
		if err := s.AddCardSchedulingHolder(newSetCardHolder("cap", "")); err != nil {
			t.Fatal(err)
		}
	},
}

// notNodeAdmissionRegistries are the other fields, with why they are not
// registries.
var notNodeAdmissionRegistries = map[string]string{
	"mu": "serializes registration; holds nothing",
}

// registryLen is the number of registrations in the i-th field of
// admission, an atomic.Pointer to a slice. The field is unexported, so its
// Load is reached through its address.
func registryLen(t *testing.T, admission reflect.Value, i int) int {
	t.Helper()
	field := admission.Field(i)
	pointer := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr()))
	load := pointer.MethodByName("Load")
	if !load.IsValid() {
		t.Fatalf("nodeAdmission.%s has no Load: a registry is an atomic.Pointer to a slice", admission.Type().Field(i).Name)
	}
	slice := load.Call(nil)[0]
	if slice.IsNil() {
		return 0
	}
	if slice.Elem().Kind() != reflect.Slice {
		t.Fatalf("nodeAdmission.%s points to %s, not a slice", admission.Type().Field(i).Name, slice.Elem().Type())
	}
	return slice.Elem().Len()
}
