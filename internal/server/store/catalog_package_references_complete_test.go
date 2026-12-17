//go:build linux && dqlite

package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// A row whose catalog package reference cannot be read is the same on every
// member, so the read lists it apart instead of failing: the material code
// skips and reports it, and none of its digests is required (ADR 0095
// decision 12, GWKS-792). The row is named by kind and id, never by value.
func TestCompleteCatalogPackageReferencesListsAnUnreadableRowApart(t *testing.T) {
	st := newTestStore(t)
	first, second, third := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	model := InferenceModel{ModelID: "org/model", Source: "user", PackageDigest: second}
	if err := st.db.Create(&model).Error; err != nil {
		t.Fatal(err)
	}
	deployment := Deployment{TenantID: DefaultTenantID, OwnerAccountID: 1, Name: "d", CatalogSelectionSnapshot: `{"runtime_assets":[{"package_digest":"` + first + `"},{"package_digest":""}]}`}
	if err := st.db.Create(&deployment).Error; err != nil {
		t.Fatal(err)
	}
	instance := Instance{TenantID: DefaultTenantID, DeploymentID: deployment.ID, DesiredStateJSON: `{"launch":{"runtime_assets":[{"package_digest":"` + strings.ToUpper(third) + `"}]}}`}
	if err := st.db.Create(&instance).Error; err != nil {
		t.Fatal(err)
	}
	read, err := st.CompleteCatalogPackageReferences(t.Context())
	got := read.Digests
	if err != nil || !reflect.DeepEqual(got, []string{first, second, third}) || len(read.Unreadable) != 0 {
		t.Fatalf("references = %+v, %v; want the three digests in order", read, err)
	}
	tolerant, err := st.ReferencedCatalogPackageDigests()
	if err != nil || !reflect.DeepEqual(tolerant, got) {
		t.Fatalf("the two reads disagree on valid references: %v, %v", tolerant, err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := st.CompleteCatalogPackageReferences(cancelled); err == nil || got.Digests != nil || got.Unreadable != nil {
		t.Fatalf("cancelled read returned %+v, %v", got, err)
	}

	for _, tc := range []struct {
		name   string
		damage func(tx *gorm.DB) error
		row    CatalogPackageReferenceRow
		want   []string
	}{
		{"model digest", func(tx *gorm.DB) error {
			return tx.Model(&model).Update("package_digest", "private-invalid").Error
		}, CatalogPackageReferenceRow{Kind: "inference model", ID: model.ID}, []string{first, third}},
		{"deployment snapshot JSON", func(tx *gorm.DB) error {
			return tx.Model(&deployment).Update("template_snapshot", `{"runtime_assets":`).Error
		}, CatalogPackageReferenceRow{Kind: "deployment", ID: deployment.ID}, []string{second, third}},
		// The valid digest beside the bad one is not required either: the
		// row counts whole or not at all.
		{"deployment asset digest", func(tx *gorm.DB) error {
			return tx.Model(&deployment).Update("template_snapshot", `{"runtime_assets":[{"package_digest":"`+first+`"},{"package_digest":"short"}]}`).Error
		}, CatalogPackageReferenceRow{Kind: "deployment", ID: deployment.ID}, []string{second, third}},
		{"instance spec JSON", func(tx *gorm.DB) error {
			return tx.Model(&instance).Update("spec", `not json`).Error
		}, CatalogPackageReferenceRow{Kind: "instance", ID: instance.ID}, []string{first, second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := st.db.Begin()
			defer tx.Rollback()
			if err := tc.damage(tx); err != nil {
				t.Fatal(err)
			}
			got, err := (&Store{db: tx, storeState: &storeState{}}).CompleteCatalogPackageReferences(t.Context())
			if err != nil || !reflect.DeepEqual(got.Digests, tc.want) || !reflect.DeepEqual(got.Unreadable, []CatalogPackageReferenceRow{tc.row}) {
				t.Fatalf("damaged %s returned %+v, %v; want %v and the row %+v apart", tc.name, got, err, tc.want, tc.row)
			}
			if strings.Contains(fmt.Sprintf("%+v", got), "private-invalid") {
				t.Fatalf("result repeats the stored value: %+v", got)
			}
		})
	}
}
