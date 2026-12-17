package search

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Every field of Document says which load model's points read it, so a new
// field cannot be stored with a plan its points never follow unnoticed: add
// its row to fieldLoadModels.
func TestEveryDocumentFieldHasALoadModel(t *testing.T) {
	names := map[string]bool{}
	typ := reflect.TypeOf(Document{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			t.Fatalf("Document.%s has no wire name", typ.Field(i).Name)
		}
		names[name] = true
		if _, ok := fieldLoadModels[name]; !ok {
			t.Errorf("Document field %q has no row in fieldLoadModels", name)
		}
	}
	for name := range fieldLoadModels {
		if !names[name] {
			t.Errorf("fieldLoadModels row %q names no Document field", name)
		}
	}
}

// A closed-loop document that sets an open-loop field is told so, field by
// field, and one that sets any other field is not: InapplicableFields follows
// fieldLoadModels for every field.
func TestInapplicableFieldsFollowTheLoadModelOfEveryField(t *testing.T) {
	typ := reflect.TypeOf(Document{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "request_rates" {
			continue // it selects the open loop
		}
		var d Document
		setNonZero(t, reflect.ValueOf(&d).Elem().Field(i))
		if d.LoadModel() != LoadClosedLoop {
			t.Fatalf("setting %s alone made the document %s", name, d.LoadModel())
		}
		got := d.InapplicableFields()
		want := fieldLoadModels[name] == LoadOpenLoop
		if slices.Contains(got, name) != want || (!want && len(got) > 0) {
			t.Errorf("closed-loop document with only %s set: InapplicableFields = %v, want %s reported = %v", name, got, name, want)
		}
	}
}

// The fields are reported in Document order, and an open-loop document
// reports none: every field it can set is one some open-loop point reads or
// one the console sends with every parameter-scan run.
func TestInapplicableFieldsOfClosedAndOpenLoopDocuments(t *testing.T) {
	closed := Document{PointDurationSeconds: 300, Burstiness: 2, MaxInFlight: 8, RequestsPerPointMultiplier: 10}
	if got := closed.InapplicableFields(); !slices.Equal(got, []string{"burstiness", "max_in_flight", "point_duration_s"}) {
		t.Fatalf("closed loop: InapplicableFields = %v", got)
	}
	open := closed
	open.RequestRates = []float64{1}
	if got := open.InapplicableFields(); got != nil || open.LoadModel() != LoadOpenLoop {
		t.Fatalf("open loop: InapplicableFields = %v, LoadModel = %s", got, open.LoadModel())
	}
}

func setNonZero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Float64:
		v.SetFloat(1)
	case reflect.Int:
		v.SetInt(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		m.SetMapIndex(reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem())
		v.Set(m)
	default:
		t.Fatalf("no non-zero value for kind %s", v.Kind())
	}
}
