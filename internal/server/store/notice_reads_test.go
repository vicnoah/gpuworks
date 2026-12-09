package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// noticeAccounts makes n accounts of the default tenant, ids 1..n in a new
// store: a read mark belongs to its account (ADR 0099 decision 1).
func noticeAccounts(t *testing.T, s *Store, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if _, _, err := s.CreateExternalUser(fmt.Sprintf("user%d", i), "acme", fmt.Sprintf("corp:%d", i)); err != nil {
			t.Fatal(err)
		}
	}
}

// Marks are kept per account and pruned when their notice is gone:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestNoticeReads' ./internal/server/store/
func TestNoticeReadsMarkListAndPrune(t *testing.T) {
	s := newTestStore(t)
	noticeAccounts(t, s, 2)
	h := s.InTenant(DefaultTenantID)
	at := time.Date(2026, 10, 22, 1, 0, 0, 0, time.UTC)
	if err := h.MarkNoticesRead(1, []string{"cve-1", "event-1"}, at); err != nil {
		t.Fatal(err)
	}
	// Marking again keeps the first time and adds nothing.
	if err := h.MarkNoticesRead(1, []string{"cve-1"}, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.MarkNoticesRead(2, []string{"cve-1"}, at); err != nil {
		t.Fatal(err)
	}
	var first NoticeRead
	if err := s.db.First(&first, "user_id = 1 AND notice_id = 'cve-1'").Error; err != nil || !first.ReadAt.Equal(at) {
		t.Fatalf("first mark = %+v, %v", first, err)
	}
	reads, err := h.NoticeReads(1)
	if err != nil || len(reads) != 2 || !reads["cve-1"] || !reads["event-1"] {
		t.Fatalf("reads = %v, %v", reads, err)
	}
	// An id that is no account has no marks and cannot be marked.
	if reads, err := h.NoticeReads(3); err != nil || len(reads) != 0 {
		t.Fatalf("a missing account's reads = %v, %v", reads, err)
	}
	if err := h.MarkNoticesRead(3, []string{"cve-1"}, at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("marking for a missing account = %v, want ErrNotFound", err)
	}
	if err := s.DeleteNoticeReadsExcept([]string{"cve-1"}); err != nil {
		t.Fatal(err)
	}
	if reads, _ := h.NoticeReads(1); len(reads) != 1 || !reads["cve-1"] {
		t.Fatalf("after prune = %v", reads)
	}
	if err := s.DeleteNoticeReadsExcept(nil); err != nil {
		t.Fatal(err)
	}
	var n int64
	if s.db.Model(&NoticeRead{}).Count(&n); n != 0 {
		t.Fatalf("%d marks left when no notice is served", n)
	}
}

// Read marks are a child table of users (ADR 0099 decisions 1 and 2): an
// account of tenant 2 marks a notice in its tenant, tenant 1's handle sees
// no marks for that account's id and cannot mark for it, and the retention
// of marks whose notice is gone removes them in both tenants.
func TestNoticeReadsStayInTheirAccountsTenant(t *testing.T) {
	s := newTestStore(t)
	first, second := s.InTenant(DefaultTenantID), secondTenant(t, s)
	ann, _, err := first.CreateExternalUser("ann", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	if err := second.MarkNoticesRead(carol.ID, []string{"cve-1", "event-1"}, at); err != nil {
		t.Fatal(err)
	}
	if err := first.MarkNoticesRead(ann.ID, []string{"event-1"}, at); err != nil {
		t.Fatal(err)
	}
	if reads, err := second.NoticeReads(carol.ID); err != nil || len(reads) != 2 || !reads["cve-1"] || !reads["event-1"] {
		t.Fatalf("tenant 2 reads its account's marks %v, %v", reads, err)
	}
	if reads, err := first.NoticeReads(carol.ID); err != nil || len(reads) != 0 {
		t.Fatalf("tenant 1 reads tenant 2's account's marks %v, %v", reads, err)
	}
	if reads, err := second.NoticeReads(ann.ID); err != nil || len(reads) != 0 {
		t.Fatalf("tenant 2 reads tenant 1's account's marks %v, %v", reads, err)
	}
	if err := first.MarkNoticesRead(carol.ID, []string{"release-1"}, at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tenant 1 marks for tenant 2's account: %v, want ErrNotFound", err)
	}
	var marks []NoticeRead
	if err := s.DB().Where("user_id = ?", carol.ID).Order("notice_id").Find(&marks).Error; err != nil || len(marks) != 2 || marks[1].NoticeID != "event-1" {
		t.Fatalf("tenant 2's account's marks after tenant 1 tried = %+v, %v", marks, err)
	}

	// The channel withdraws event-1: its marks go in both tenants.
	if err := s.DeleteNoticeReadsExcept([]string{"cve-1"}); err != nil {
		t.Fatal(err)
	}
	if reads, _ := second.NoticeReads(carol.ID); len(reads) != 1 || !reads["cve-1"] {
		t.Fatalf("tenant 2's marks after the withdrawal = %v", reads)
	}
	if reads, _ := first.NoticeReads(ann.ID); len(reads) != 0 {
		t.Fatalf("tenant 1's marks after the withdrawal = %v", reads)
	}
}

func TestUsageReportLastDayRoundTrip(t *testing.T) {
	s := newTestStore(t)
	if day, err := s.UsageReportLastDay(); err != nil || day != "" {
		t.Fatalf("fresh = %q, %v", day, err)
	}
	if err := s.SetUsageReportLastDay("2026-10-21"); err != nil {
		t.Fatal(err)
	}
	if day, err := s.UsageReportLastDay(); err != nil || day != "2026-10-21" {
		t.Fatalf("day = %q, %v", day, err)
	}
	// Stored as JSON, like every setting, so the settings list stays valid.
	if raw := s.GetSetting(SettingUsageReportLastDay); raw != `"2026-10-21"` {
		t.Fatalf("stored %q", raw)
	}
}

func noticeReadsDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(memdb.DSN(t, "")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sql, err := db.DB(); err == nil {
			_ = sql.Close()
		}
	})
	return db
}

func TestNoticeReadsMigrationCreatesItsTableOnce(t *testing.T) {
	db := noticeReadsDB(t)
	m := migrationByName(t, "notice_reads")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasTable("notice_reads") {
		t.Fatal("notice_reads is missing")
	}
	for _, col := range []string{"user_id", "notice_id", "read_at"} {
		if !db.Migrator().HasColumn("notice_reads", col) {
			t.Fatalf("column %s is missing", col)
		}
	}
	if err := db.Exec(`INSERT INTO notice_reads (user_id, notice_id, read_at) VALUES (1, 'a', '2026-10-22 00:00:00')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO notice_reads (user_id, notice_id, read_at) VALUES (1, 'a', '2026-10-22 00:00:00')`).Error; err == nil {
		t.Fatal("the same user and notice were stored twice")
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if err := m.Apply(db); err != nil {
		t.Fatalf("second application: %v", err)
	}
	var markers int64
	if err := db.Model(&SchemaMigration{}).Where("version = ? AND name = ?", m.Version, m.Name).Count(&markers).Error; err != nil || markers != 1 {
		t.Fatalf("markers=%d, error=%v", markers, err)
	}
}

func TestNoticeReadsMigrationRollsBackAndCanRetry(t *testing.T) {
	db := noticeReadsDB(t)
	m := migrationByName(t, "notice_reads")
	if err := db.Exec(fmt.Sprintf(`CREATE TRIGGER fail_notice_reads_marker BEFORE INSERT ON schema_migrations WHEN NEW.version=%d BEGIN SELECT RAISE(ABORT, 'injected marker failure'); END`, m.Version)).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err == nil {
		t.Fatal("injected marker failure did not fail the migration")
	}
	if db.Migrator().HasTable("notice_reads") {
		t.Fatal("the table survived a failed migration")
	}
	if err := db.Exec(`DROP TRIGGER fail_notice_reads_marker`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil || !db.Migrator().HasTable("notice_reads") {
		t.Fatalf("retry after the injected failure: %v", err)
	}
}
