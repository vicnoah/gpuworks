//go:build tenantguard

package store

import (
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Run with the tag that compiles the check in, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTenantGuardCrossTenant ./internal/server/store/

// The cross-tenant handle reads and deletes every tenant's rows, in raw
// SQL, joins and subqueries too, because each of its call sites is listed
// by function (scripts/arch-constraints.md). It never writes a
// tenant-owned or child table in raw SQL, however the table is named, and
// raw SQL of it that names one has no comment; it updates such rows only
// through GORM, never moving one to another tenant or parent, and a clause
// of it writes no other table and replaces no conflicting row. From a
// tenant handle the same forms stay refused.
func TestTenantGuardCrossTenantHandleReadsEveryTenantButNeverInserts(t *testing.T) {
	st, first, _ := openChildFixture(t)
	across := func() crossTenantDB { return acrossTenants(probeTenantGuard(st.db)) }
	h := probeTenantGuard(first.db())
	var n int64

	passed(t, "a raw count of a tenant-owned table", across().db.Raw("SELECT count(*) FROM fixture_deployments").Scan(&n).Error)
	if n != 2 {
		t.Fatalf("the raw count read %d deployments, want both tenants' 2", n)
	}
	passed(t, "a raw read of a child joined to its parent", across().db.Raw(
		"SELECT count(*) FROM fixture_events JOIN fixture_deployments ON fixture_deployments.id = fixture_events.deployment_id").Scan(&n).Error)
	if n != 2 {
		t.Fatalf("the raw join read %d events, want 2", n)
	}
	passed(t, "a raw delete of a child", across().db.Exec("DELETE FROM fixture_events WHERE deployment_id = ?", 4).Error)
	passed(t, "a GORM join onto a tenant-owned table", across().db.Model(&fixtureEvent{}).
		Joins("JOIN fixture_deployments ON fixture_deployments.id = fixture_events.deployment_id").Count(&n).Error)
	passed(t, "a subquery on a tenant-owned table", across().db.Model(&fixtureEvent{}).
		Where("deployment_id IN (?)", across().db.Model(&fixtureDeployment{}).Select("id")).Count(&n).Error)
	passed(t, "a tenant-owned table under an alias", across().db.Table("fixture_deployments AS d").Count(&n).Error)
	if err := st.DB().Exec("CREATE TABLE guard_copies (id integer)").Error; err != nil {
		t.Fatal(err)
	}
	passed(t, "an INSERT ... SELECT into a platform table", across().db.Exec("INSERT INTO guard_copies (id) SELECT id FROM fixture_deployments").Error)

	passed(t, "an update of a platform table that reads a tenant-owned one", across().db.Exec("UPDATE guard_copies SET id = id WHERE id IN (SELECT id FROM fixture_deployments)").Error)

	// No raw write of a tenant-owned or child table, however the table is
	// written: with a schema, in any quotes, in single quotes (which SQLite
	// reads as the name there), right after the keyword.
	for _, sql := range []string{
		"INSERT INTO fixture_deployments (id, tenant_id, state) VALUES (9, 1, 'x')",
		"INSERT INTO `fixture_events` (deployment_id, kind) VALUES (1, 'x')",
		"INSERT INTO fixture_events (deployment_id, kind) SELECT id, 'x' FROM fixture_deployments",
		"WITH d AS (SELECT id FROM fixture_deployments) INSERT INTO fixture_events (deployment_id, kind) SELECT id, 'x' FROM d",
		"REPLACE INTO fixture_events (id, deployment_id, kind) VALUES (1, 1, 'x')",
		"UPDATE nodes SET name = name; INSERT INTO fixture_events (deployment_id) VALUES (1)",
		"INSERT INTO main.fixture_deployments (id, tenant_id, state) VALUES (10, 1, 'x')",
		`INSERT INTO "main"."fixture_deployments" (id, tenant_id, state) VALUES (11, 1, 'x')`,
		`INSERT INTO"fixture_deployments" (id, tenant_id, state) VALUES (13, 1, 'x')`,
		"INSERT INTO 'fixture_deployments' (id, tenant_id, state) VALUES (20, 1, 'x')",
		"INSERT INTO main.fixture_events (deployment_id, kind) VALUES (1, 'x')",
		"UPDATE fixture_events SET kind = 'b' WHERE kind = 'a'",
		"UPDATE fixture_deployments SET state = 'x' WHERE tenant_id = 2",
		"UPDATE fixture_deployments SET tenant_id = 2 WHERE id = 1",
		"UPDATE main.fixture_deployments SET state = 'x', tenant_id = 2 WHERE id = 1",
		`UPDATE"fixture_deployments" SET tenant_id = 2 WHERE id = 1`,
		"UPDATE[fixture_deployments] SET tenant_id = 2 WHERE id = 1",
		"UPDATE'fixture_deployments' SET tenant_id = 2 WHERE id = 1",
		"UPDATE 'fixture_deployments' SET tenant_id = 2 WHERE id = 1",
		"UPDATE OR REPLACE fixture_deployments SET state = 'x' WHERE id = 1",
		`UPDATE OR REPLACE"fixture_deployments" SET state = 'x' WHERE id = 1`,
		"UPDATE OR IGNORE fixture_deployments SET state = 'x' WHERE id = 2",
		`UPDATE fixture_deployments SET state = "from", tenant_id = 2 WHERE id = 1`,
		"UPDATE fixture_events SET kind = (SELECT 'z' WHERE 1), deployment_id = 4 WHERE deployment_id = 1",
		"UPDATE fixture_deployments SET rowid = 99 WHERE id = 1",
	} {
		refused(t, sql, across().db.Exec(sql).Error)
	}
	// Raw SQL that names one has no comment: a quote in a comment would
	// hide the rest of the statement from the check.
	for _, sql := range []string{
		"INSERT INTO/**/fixture_deployments (id, tenant_id, state) VALUES (12, 1, 'x')",
		"INSERT INTO -- c\n fixture_deployments (id, tenant_id, state) VALUES (14, 1, 'x')",
		"UPDATE fixture_deployments /* ' */ SET tenant_id = 2 /* ' */ WHERE id = 1",
		"INSERT INTO /*'*/ fixture_deployments (id, tenant_id, state) VALUES (30, 1, 'x') --'",
		"UPDATE fixture_events SET kind = 'q' -- the deployment's parent\n, deployment_id = 4 WHERE deployment_id = 1",
		"SELECT count(*) FROM fixture_deployments -- all of them",
	} {
		refused(t, sql, across().db.Exec(sql).Error)
	}
	passed(t, "a comment in raw SQL naming no guarded table", across().db.Exec("UPDATE guard_copies SET id = id -- platform").Error)
	refused(t, "a GORM insert", across().db.Create(&fixtureDeployment{ID: 9, TenantID: 1}).Error)
	var changed int64
	if err := st.DB().Raw("SELECT count(*) FROM fixture_deployments WHERE id >= 9 OR (id = 1 AND tenant_id <> 1)").Scan(&changed).Error; err != nil || changed != 0 {
		t.Fatalf("%d rows were inserted or moved past the check (%v)", changed, err)
	}

	// An update goes through GORM, which refuses one that moves a row to
	// another tenant or the children of a parent to another parent.
	refused(t, "an update that moves a row to another tenant", across().db.Model(&fixtureDeployment{}).Where("id = ?", 1).Update("tenant_id", 2).Error)
	refused(t, "an update that moves a child under another parent", across().db.Model(&fixtureEvent{}).Where("deployment_id = ?", 1).Update("deployment_id", 2).Error)
	for _, column := range []string{"id", "rowid", "_rowid_", "oid"} {
		refused(t, "an update of a parent's "+column, across().db.Model(&fixtureDeployment{}).Where("id = ?", 1).Update(column, 99).Error)
	}
	passed(t, "an update of another column", across().db.Model(&fixtureDeployment{}).Where("id = ?", 1).Update("state", "stopped").Error)
	passed(t, "an update of every tenant's child rows", across().db.Model(&fixtureEvent{}).Where("kind = ?", "a").Update("kind", "b").Error)

	// The tenant handle still may not.
	refused(t, "a raw read from a tenant handle", h.Raw("SELECT count(*) FROM fixture_deployments").Scan(&n).Error)
	refused(t, "a join from a tenant handle", h.Model(&fixtureDeployment{}).Where("tenant_id = ?", DefaultTenantID).
		Joins("JOIN fixture_keys ON fixture_keys.id = fixture_deployments.id").Count(&n).Error)
}

// A deployment is inserted with its owner, an account of its tenant, and
// an instance in its deployment's tenant (ADR 0099 decisions 1 and 3); only
// migration 265 writes owner 0, for the rows from before owners.
func TestTenantGuardChecksDeploymentOwnersAndInstanceTenants(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	h, other := probeTenantGuard(first.db()), probeTenantGuard(second.db())

	refused(t, "a deployment without its owner", h.Create(&Deployment{TenantID: DefaultTenantID, Name: "a"}).Error)
	refused(t, "a map deployment without its owner", h.Model(&Deployment{}).Create(map[string]any{"tenant_id": 1, "name": "b"}).Error)
	refused(t, "a deployment owned by another tenant's account", h.Create(&Deployment{TenantID: DefaultTenantID, OwnerAccountID: carol.ID, Name: "c"}).Error)
	owned := &Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "d"}
	passed(t, "a deployment owned by an account of its tenant", other.Create(owned).Error)
	mine := &Deployment{TenantID: DefaultTenantID, OwnerAccountID: dora.ID, Name: "e"}
	passed(t, "a deployment owned by the default tenant's account", h.Create(mine).Error)

	refused(t, "an instance of another tenant's deployment", h.Create(&Instance{TenantID: DefaultTenantID, UUID: "x", DeploymentID: owned.ID}).Error)
	refused(t, "an instance of no deployment", h.Create(&Instance{TenantID: DefaultTenantID, UUID: "y", DeploymentID: 999}).Error)
	passed(t, "an instance of its tenant's deployment", h.Create(&Instance{TenantID: DefaultTenantID, UUID: "z", DeploymentID: mine.ID}).Error)

	// An instance's events and model reads name its parents, which the
	// child check reads: another tenant's deployment or instance is refused.
	refused(t, "an event under another tenant's deployment", h.Create(&InstanceEvent{DeploymentID: owned.ID, Kind: "state"}).Error)
	refused(t, "an event with no deployment", h.Create(&InstanceEvent{InstanceID: 1, Kind: "state"}).Error)
	refused(t, "node requirements of another tenant's deployment", h.Create(&DeploymentNodeRequirement{DeploymentID: owned.ID, Key: "zone", Value: "a"}).Error)
	refused(t, "a read of events with no parent", h.Where("instance_uuid = ?", "z").Find(&[]InstanceEvent{}).Error)
	refused(t, "a read of another tenant's events", h.Where("deployment_id = ?", owned.ID).Find(&[]InstanceEvent{}).Error)
	refused(t, "a read of deployments without the tenant", h.Where("id = ?", owned.ID).Find(&[]Deployment{}).Error)
	refused(t, "a read of another tenant's deployments", second.deployments(h).Find(&[]Deployment{}).Error)
}

// An API key is inserted in its owner's tenant, a key without an owner only
// in the default tenant, and a grant names a key and a deployment of the
// handle's tenant (ADR 0099 decisions 1 and 2).
func TestTenantGuardChecksAPIKeyOwnersAndGrants(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	h, other := probeTenantGuard(first.db()), probeTenantGuard(second.db())
	refused(t, "a key owned by another tenant's account", h.Create(&APIKey{TenantID: DefaultTenantID, Prefix: "gw_a", UserID: carol.ID}).Error)
	refused(t, "a key without an owner outside the default tenant", other.Create(&APIKey{TenantID: 2, Prefix: "gw_b"}).Error)
	mine := &APIKey{TenantID: DefaultTenantID, Prefix: "gw_c", UserID: dora.ID}
	passed(t, "a key owned by an account of its tenant", h.Create(mine).Error)
	passed(t, "the default key", h.Create(&APIKey{TenantID: DefaultTenantID, Prefix: "gw_d"}).Error)
	theirs := &APIKey{TenantID: 2, Prefix: "gw_e", UserID: carol.ID}
	passed(t, "a key of tenant 2", other.Create(theirs).Error)

	dep := &Deployment{TenantID: 2, OwnerAccountID: carol.ID, Name: "d"}
	passed(t, "tenant 2's deployment", other.Create(dep).Error)
	refused(t, "a grant of another tenant's deployment", h.Create(&APIKeyDeployment{APIKeyID: mine.ID, DeploymentID: dep.ID}).Error)
	refused(t, "a grant on another tenant's key", h.Create(&APIKeyDeployment{APIKeyID: theirs.ID, DeploymentID: dep.ID}).Error)
	passed(t, "a grant of tenant 2's key on its deployment", other.Create(&APIKeyDeployment{APIKeyID: theirs.ID, DeploymentID: dep.ID}).Error)
	refused(t, "a read of another tenant's grants", h.Where("api_key_id = ?", theirs.ID).Find(&[]APIKeyDeployment{}).Error)
	refused(t, "a read of keys without the tenant", h.Where("prefix = ?", "gw_e").Find(&[]APIKey{}).Error)
}

// A benchmark run is inserted in its creator's tenant, a run no account
// created in any tenant, and a point names a run of the handle's tenant
// (ADR 0099 decisions 1 and 2).
func TestTenantGuardChecksBenchmarkCreatorsAndPoints(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	h, other := probeTenantGuard(first.db()), probeTenantGuard(second.db())
	refused(t, "a run created by another tenant's account", h.Create(&BenchmarkRun{TenantID: DefaultTenantID, Name: "a", CreatedBy: carol.ID}).Error)
	mine := &BenchmarkRun{TenantID: DefaultTenantID, Name: "b", CreatedBy: dora.ID}
	passed(t, "a run created by an account of its tenant", h.Create(mine).Error)
	passed(t, "a run no account created", other.Create(&BenchmarkRun{TenantID: 2, Name: "c"}).Error)
	theirs := &BenchmarkRun{TenantID: 2, Name: "d", CreatedBy: carol.ID}
	passed(t, "a run of tenant 2", other.Create(theirs).Error)

	refused(t, "a point of another tenant's run", h.Create(&BenchmarkPoint{RunID: theirs.ID, Seq: 1}).Error)
	passed(t, "a point of the tenant's run", h.Create(&BenchmarkPoint{RunID: mine.ID, Seq: 1}).Error)
	refused(t, "a read of another tenant's points", h.Where("run_id = ?", theirs.ID).Find(&[]BenchmarkPoint{}).Error)
	refused(t, "a read of runs without the tenant", h.Where("name = ?", "d").Find(&[]BenchmarkRun{}).Error)
}

// A batch and a batch file are in the tenant of their account and of their
// key, each 0 when there is none (ADR 0099 decisions 1 and 3).
func TestTenantGuardChecksBatchAccountsAndKeys(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.CreateAPIKey("carol-key", carol.ID); err != nil {
		t.Fatal(err)
	}
	keys, err := second.ListAPIKeys()
	if err != nil || len(keys) != 1 {
		t.Fatalf("tenant 2 keys = %+v (%v)", keys, err)
	}
	theirKey := keys[0].ID
	at := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	batch := func(id string, user, key uint) *Batch {
		b := newBatchRow(id, user, at)
		b.TenantID, b.APIKeyID = DefaultTenantID, key
		return b
	}
	file := func(id string, user, key uint) *BatchFile {
		return &BatchFile{ID: id, TenantID: DefaultTenantID, UserID: user, APIKeyID: key, Purpose: BatchFilePurposeInput, Filename: "in.jsonl", CreatedAt: at}
	}
	h := probeTenantGuard(first.db())
	refused(t, "a batch of another tenant's account", h.Create(batch("batch_a", carol.ID, 0)).Error)
	refused(t, "a batch sent with another tenant's key", h.Create(batch("batch_b", 0, theirKey)).Error)
	refused(t, "a file of another tenant's account", h.Create(file("file-a", carol.ID, 0)).Error)
	refused(t, "a file sent with another tenant's key", h.Create(file("file-b", 0, theirKey)).Error)
	passed(t, "a batch of an account of the tenant", h.Create(batch("batch_c", dora.ID, 0)).Error)
	passed(t, "a file of an account of the tenant", h.Create(file("file-c", dora.ID, 0)).Error)
	passed(t, "a batch with no account or key", h.Create(batch("batch_d", 0, 0)).Error)
}

// A usage row is written in its handle's tenant, and an upsert adds to a row
// only when its conflict target holds the tenant: without it the row it
// updates could be another tenant's (ADR 0099 decision 3).
func TestTenantGuardChecksUsageUpserts(t *testing.T) {
	st := newTestStore(t)
	first, _ := probe(t, st)
	h := probeTenantGuard(first.db())
	refused(t, "an hour row of another tenant", h.Create(&UsageHourly{HourMS: 1, TenantID: 2, APIKeyID: 3}).Error)
	withoutTenant := clause.OnConflict{
		Columns:   []clause.Column{{Name: "hour_ms"}, {Name: "api_key_id"}, {Name: "user_id"}, {Name: "deployment_id"}, {Name: "source"}},
		DoUpdates: clause.Assignments(map[string]any{"requests": gorm.Expr("requests + excluded.requests")}),
	}
	refused(t, "an upsert whose conflict target lacks tenant_id", h.Clauses(withoutTenant).Create(&UsageHourly{HourMS: 1, TenantID: 1, APIKeyID: 3}).Error)
	rows := []UsageHourly{{HourMS: 1, TenantID: 1, APIKeyID: 3, UsageCounts: UsageCounts{Requests: 1}}}
	passed(t, "the usage upsert", h.Clauses(usageHourUpsert).Create(&rows).Error)
	rows[0].Requests = 2
	passed(t, "the usage upsert again", probeTenantGuard(first.db()).Clauses(usageHourUpsert).Create(&rows).Error)
	var got []UsageHourly
	if err := first.reader().Where("tenant_id = ?", first.Tenant()).Find(&got).Error; err != nil || len(got) != 1 || got[0].Requests != 3 {
		t.Fatalf("rows = %+v (%v), want one row of 3 requests", got, err)
	}
}

// A notice read mark names an account of the handle's tenant, read or
// written (ADR 0099 decision 2).
func TestTenantGuardChecksNoticeReadAccounts(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, _, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, _, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	h, other := probeTenantGuard(first.db()), probeTenantGuard(second.db())
	at := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	refused(t, "a mark for another tenant's account", h.Create(&NoticeRead{UserID: carol.ID, NoticeID: "a", ReadAt: at}).Error)
	passed(t, "a mark for an account of the tenant", h.Create(&NoticeRead{UserID: dora.ID, NoticeID: "a", ReadAt: at}).Error)
	passed(t, "a mark in tenant 2", other.Create(&NoticeRead{UserID: carol.ID, NoticeID: "a", ReadAt: at}).Error)
	refused(t, "a read of another tenant's account's marks", h.Where("user_id = ?", carol.ID).Find(&[]NoticeRead{}).Error)
	refused(t, "a read of marks without the account", h.Where("notice_id = ?", "a").Find(&[]NoticeRead{}).Error)
	passed(t, "a read of the account's marks", h.Where("user_id = ?", dora.ID).Find(&[]NoticeRead{}).Error)
}

// A management session, platform token or sign-in ticket is inserted in its
// account's tenant (ADR 0094 decision 6), and read or deleted only with its
// tenant's predicate or through the cross-tenant handle's lookups by hash.
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestTenantGuardKeepsCredentialsInTheirAccountsTenant ./internal/server/store/
func TestTenantGuardKeepsCredentialsInTheirAccountsTenant(t *testing.T) {
	st := newTestStore(t)
	first, second := probe(t, st)
	dora, doraLink, err := first.CreateExternalUser("dora", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	carol, carolLink, err := second.CreateExternalUser("carol", "acme", "corp:9")
	if err != nil {
		t.Fatal(err)
	}
	h, other := probeTenantGuard(first.db()), probeTenantGuard(second.db())
	later := time.Now().UTC().Add(time.Hour)

	refused(t, "a session in the default tenant for another tenant's account", h.Create(&ManagementSession{TokenHash: "s1", TenantID: DefaultTenantID, UserID: carol.ID, ExpiresAt: later, AbsoluteExpiresAt: later}).Error)
	refused(t, "a token in the default tenant for another tenant's account", h.Create(&PlatformToken{TenantID: DefaultTenantID, UserID: carol.ID, Hash: "t1", Scope: PlatformTokenRead}).Error)
	refused(t, "a ticket in the default tenant for another tenant's account", h.Create(&SignInTicket{TenantID: DefaultTenantID, TokenHash: "k1", UserID: carol.ID, IdentityID: carolLink.ID, Source: "acme", Handle: testHandle, ExpiresAt: later}).Error)
	refused(t, "a session that names another tenant than its handle's", h.Create(&ManagementSession{TokenHash: "s2", TenantID: 2, UserID: carol.ID, ExpiresAt: later, AbsoluteExpiresAt: later}).Error)
	passed(t, "a session of an account of its tenant", other.Create(&ManagementSession{TokenHash: "s3", TenantID: 2, UserID: carol.ID, ExpiresAt: later, AbsoluteExpiresAt: later}).Error)
	passed(t, "a token of an account of its tenant", h.Create(&PlatformToken{TenantID: DefaultTenantID, UserID: dora.ID, Hash: "t2", Scope: PlatformTokenRead}).Error)
	passed(t, "a ticket of an account of its tenant", h.Create(&SignInTicket{TenantID: DefaultTenantID, TokenHash: "k2", UserID: dora.ID, IdentityID: doraLink.ID, Source: "acme", Handle: testHandle, ExpiresAt: later}).Error)

	refused(t, "a read of sessions without the tenant", h.Where("user_id = ?", carol.ID).Find(&[]ManagementSession{}).Error)
	refused(t, "a delete of tokens without the tenant", h.Where("user_id = ?", dora.ID).Delete(&PlatformToken{}).Error)
	refused(t, "a read of another tenant's sessions", second.sessions(h).Find(&[]ManagementSession{}).Error)
	refused(t, "a read of tickets from the store's own handle", probeTenantGuard(st.db).Where("token_hash = ?", "k2").Find(&[]SignInTicket{}).Error)
	passed(t, "a read of the tenant's sessions", second.sessions(other).Where("user_id = ?", carol.ID).Find(&[]ManagementSession{}).Error)
	var found SignInTicket
	passed(t, "a ticket found by its hash across tenants", signInTicketByHash(probeTenantGuard(st.db), "k2", &found))
	if found.UserID != dora.ID {
		t.Fatalf("the ticket found by hash = %+v", found)
	}
}
