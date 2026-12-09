package store

import (
	"errors"
	"testing"
	"time"
)

// Run with the tag that compiles the dynamic check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestTenantBatches' ./internal/server/store/

// Batches and their files are tenant data (ADR 0099 decision 1): a tenant
// lists, reads, deletes and cancels only its own, a batch or file of another
// tenant reads as missing by its id, and the executor's whole-installation
// reads see every tenant's and write a batch's results in its tenant.
func TestTenantBatchesStayInTheirTenant(t *testing.T) {
	st := newTestStore(t)
	first, second := st.InTenant(DefaultTenantID), secondTenant(t, st)
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		h          *TenantStore
		file, name string
	}{{first, "file-mine", "batch_mine"}, {second, "file-theirs", "batch_theirs"}} {
		if err := c.h.CreateBatchFile(&BatchFile{ID: c.file, UserID: 1, Purpose: BatchFilePurposeInput, Filename: "in.jsonl", Lines: 1, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := c.h.CreateBatch(&Batch{ID: c.name, UserID: 1, Endpoint: "/v1/chat/completions", InputFileID: c.file, CompletionWindow: "24h",
			Status: BatchInProgress, Total: 1, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}, map[string]string{"team": c.name}); err != nil {
			t.Fatal(err)
		}
	}
	all := BatchOwnerFilter{}
	for _, c := range []struct {
		h                  *TenantStore
		own, other         string
		ownFile, otherFile string
	}{{first, "batch_mine", "batch_theirs", "file-mine", "file-theirs"}, {second, "batch_theirs", "batch_mine", "file-theirs", "file-mine"}} {
		batches, total, err := c.h.ListBatchesPage(all, nil, 0, 10)
		if err != nil || total != 1 || len(batches) != 1 || batches[0].ID != c.own || batches[0].TenantID != c.h.Tenant() {
			t.Fatalf("tenant %d lists %+v (%d, %v), want only %s", c.h.Tenant(), batches, total, err, c.own)
		}
		if after, err := c.h.ListBatchesAfter(all, "", 10); err != nil || len(after) != 1 || after[0].ID != c.own {
			t.Fatalf("tenant %d cursor-lists %+v (%v)", c.h.Tenant(), after, err)
		}
		if files, err := c.h.ListBatchFiles(all, "", "", 10); err != nil || len(files) != 1 || files[0].ID != c.ownFile {
			t.Fatalf("tenant %d lists files %+v (%v)", c.h.Tenant(), files, err)
		}
		if counts, err := c.h.CountBatchesByStatus(all, []string{BatchInProgress}); err != nil || counts[BatchInProgress] != 1 {
			t.Fatalf("tenant %d counts %v (%v)", c.h.Tenant(), counts, err)
		}
		if meta, err := c.h.BatchMetadataOf([]string{c.own}); err != nil || meta[c.own]["team"] != c.own {
			t.Fatalf("tenant %d metadata %v (%v)", c.h.Tenant(), meta, err)
		}
		// Another tenant's batch id names no metadata, with or without
		// the dynamic check.
		if meta, err := c.h.BatchMetadataOf([]string{c.own, c.other}); err != nil || len(meta) != 1 || meta[c.other] != nil {
			t.Fatalf("tenant %d reads metadata %v (%v), want only its own", c.h.Tenant(), meta, err)
		}
		if _, err := c.h.GetBatch(c.other); !errors.Is(err, ErrNotFound) {
			t.Fatalf("tenant %d reads the other tenant's batch: %v", c.h.Tenant(), err)
		}
		if _, err := c.h.GetBatchFile(c.otherFile); !errors.Is(err, ErrNotFound) {
			t.Fatalf("tenant %d reads the other tenant's file: %v", c.h.Tenant(), err)
		}
		if err := c.h.DeleteBatchFile(c.otherFile); !errors.Is(err, ErrNotFound) {
			t.Fatalf("tenant %d deletes the other tenant's file: %v", c.h.Tenant(), err)
		}
		if _, err := c.h.RequestBatchCancel(c.other, now); !errors.Is(err, ErrNotFound) {
			t.Fatalf("tenant %d cancels the other tenant's batch: %v", c.h.Tenant(), err)
		}
	}
	// The other tenant's batch is untouched by the refused cancel.
	if b, err := second.GetBatch("batch_theirs"); err != nil || b.Status != BatchInProgress {
		t.Fatalf("tenant 2's batch after tenant 1's cancel = %+v (%v)", b, err)
	}
	// The executor reads every tenant's unfinished batches and ends one in
	// its own tenant, its result file with it.
	unfinished, err := st.UnfinishedBatches()
	if err != nil || len(unfinished) != 2 {
		t.Fatalf("unfinished across tenants = %+v (%v), want both", unfinished, err)
	}
	if err := st.FinishBatch("batch_theirs", BatchFinish{Status: BatchCompleted, At: now, Completed: 1,
		Output: &BatchFile{ID: "file-theirs-out", UserID: 1, Purpose: BatchFilePurposeOutput, Filename: "out.jsonl"}}); err != nil {
		t.Fatal(err)
	}
	out, err := second.GetBatchFile("file-theirs-out")
	if err != nil || out.TenantID != 2 {
		t.Fatalf("the result file of tenant 2's batch = %+v (%v), want it in tenant 2", out, err)
	}
	if _, err := first.GetBatchFile("file-theirs-out"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tenant 1 reads tenant 2's result file: %v", err)
	}
}
