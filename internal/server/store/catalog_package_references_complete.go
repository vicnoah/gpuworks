//go:build linux && dqlite

package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

// CatalogPackageReferences is every catalog package a cluster member must
// hold, read from one bounded database snapshot, and the rows whose
// reference cannot be read.
type CatalogPackageReferences struct {
	// Digests lists the packages, lowercase, sorted, without repeats.
	Digests []string
	// Unreadable lists the rows whose package reference is not valid JSON
	// or not a SHA-256, in the order of the four tables, then by id. Such a
	// row is the same on every member: the material code skips it and
	// reports it, it closes no member (ADR 0095 decision 12). None of its
	// digests is in Digests, not even a valid one beside the bad one.
	Unreadable []CatalogPackageReferenceRow
}

// CatalogPackageReferenceRow names one row by its kind ("inference model",
// "inference spec", "deployment" or "instance") and id; never by its value.
type CatalogPackageReferenceRow struct {
	Kind string
	ID   uint
}

// CompleteCatalogPackageReferences reads the catalog packages a cluster
// member must hold from one bounded database snapshot. Unlike
// ReferencedCatalogPackageDigests it does not drop a reference it cannot
// read without saying so: such a row is listed in Unreadable, so a member
// copying or proving packages knows its list left a row out. Package
// collection reads the references itself and still fails on such a row.
func (s *Store) CompleteCatalogPackageReferences(ctx context.Context) (CatalogPackageReferences, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var rows []struct {
		Source int
		ID     uint
		Value  string
	}
	// One statement keeps a single read snapshot and stays out of the writer
	// admission queue.
	const query = `SELECT 0 AS source, id, package_digest AS value FROM inference_models WHERE package_digest <> ''
		UNION ALL SELECT 1, id, package_digest FROM inference_specs WHERE package_digest <> ''
		UNION ALL SELECT 2, id, template_snapshot FROM deployments WHERE template_snapshot <> ''
		UNION ALL SELECT 3, id, spec FROM instances WHERE spec <> ''`
	if err := acrossTenants(s.db).db.WithContext(ctx).Raw(query).Scan(&rows).Error; err != nil {
		return CatalogPackageReferences{}, fmt.Errorf("read catalog package reference inventory: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return CatalogPackageReferences{}, err
	}
	slices.SortFunc(rows, func(a, b struct {
		Source int
		ID     uint
		Value  string
	}) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.ID, b.ID))
	})
	var result CatalogPackageReferences
	references := map[string]struct{}{}
	for source, kind := range []string{"inference model", "inference spec", "deployment", "instance"} {
		for _, row := range rows {
			if row.Source != source {
				continue
			}
			// A row counts whole or not at all.
			own := map[string]struct{}{}
			if err := addCompleteCatalogPackageReference(own, kind, row.ID, row.Value); err != nil {
				result.Unreadable = append(result.Unreadable, CatalogPackageReferenceRow{Kind: kind, ID: row.ID})
				continue
			}
			maps.Copy(references, own)
		}
	}
	result.Digests = make([]string, 0, len(references))
	for digest := range references {
		result.Digests = append(result.Digests, digest)
	}
	slices.Sort(result.Digests)
	return result, nil
}
