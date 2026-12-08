package store

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openLimitsMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	// Migration 262 runs before deployments take a tenant (migration 265),
	// on the table the earlier migrations built (migration_resource_shapes.go).
	if err := db.AutoMigrate(&SchemaMigration{}, &deploymentBeforeTenants{}, &InferenceSpecRow{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// limitsMigrationFixture is what an installation upgrading to typed container
// limits holds: limits written into docker args in every spelling docker
// takes, in a deployment's own overrides, its template snapshot and a template
// spec, beside rows that state none.
func limitsMigrationFixture(t *testing.T, db *gorm.DB) {
	t.Helper()
	deployments := []deploymentBeforeTenants{
		{Name: "cpus-and-memory", ContainerOverrides: `{"docker_args":["--cpus=2.5","--ulimit","memlock=-1","--memory","64g"],"env":{"A":"1"}}`},
		{Name: "quota-and-short", ContainerOverrides: `{"docker_args":["--cpu-quota=150000","--cpu-period","50000","-m1.5g","--memory-swap=-1","--memory-reservation 8g"]}`},
		{Name: "cpus-wins", ContainerOverrides: `{"docker_args":["--cpus","4","--cpu-quota=200000","--memory=lots","--privileged"]}`},
		{Name: "stated-already", ContainerOverrides: `{"docker_args":["-itm","16g"]}`, MemoryLimitBytes: 8 << 30},
		{Name: "nothing-to-move", ContainerOverrides: `{"env":{"B":"2"},"docker_args":["--ipc=host","--cpuset-cpus","0-7"]}`},
		{Name: "template-memory", CatalogSelectionSnapshot: `{"docker_args":["--memory=32g","--cap-add=SYS_PTRACE"],"engine":"vllm","gpus":{"vendor":"nvidia","count":1},"shm_bytes":1024}`},
		{Name: "old-snapshot", CatalogSelectionSnapshot: `{"docker_args":["--cap-add=SYS_PTRACE"],"engine":"vllm","shm_bytes":1024}`},
	}
	for i := range deployments {
		if err := db.Create(&deployments[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, spec := range []InferenceSpecRow{
		{Name: "spec-memory", DockerArgs: `["--memory","96g","--cap-add=SYS_PTRACE"]`},
		{Name: "spec-cpus", DockerArgs: `["--cpus=8"]`},
		{Name: "spec-plain", DockerArgs: `["--cap-add=SYS_NICE"]`},
	} {
		if err := db.Create(&spec).Error; err != nil {
			t.Fatal(err)
		}
	}
}

type limitsRow struct {
	ContainerOverrides, TemplateSnapshot string
	CPULimitMillis, MemoryLimitBytes     int64
}

func readLimitsRow(t *testing.T, db *gorm.DB, name string) limitsRow {
	t.Helper()
	var row limitsRow
	if err := db.Model(&Deployment{}).Select("container_overrides, template_snapshot, cpu_limit_millis, memory_limit_bytes").Where("name = ?", name).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func readSpecLimits(t *testing.T, db *gorm.DB, name string) (string, int64, int64) {
	t.Helper()
	var row struct {
		DockerArgs                       string
		CPULimitMillis, MemoryLimitBytes int64
	}
	if err := db.Model(&InferenceSpecRow{}).Select("docker_args, cpu_limit_millis, memory_limit_bytes").Where("name = ?", name).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row.DockerArgs, row.CPULimitMillis, row.MemoryLimitBytes
}

// The upgrade moves every limit written in docker args into the typed fields
// (ADR 0121 decision 8 and the 2026-12-04 amendment): no limit option is left
// in a deployment's overrides, a template snapshot or a template spec, what
// has no field is dropped and logged, and rows without such an option keep
// their bytes.
func TestContainerLimitsMoveOutOfDockerArgs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	db := openLimitsMigrationDB(t)
	limitsMigrationFixture(t, db)
	m := migrationByVersion(t, 262)
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]limitsRow{
		"cpus-and-memory": {ContainerOverrides: `{"docker_args":["--ulimit","memlock=-1"],"env":{"A":"1"}}`, CPULimitMillis: 2500, MemoryLimitBytes: 64 << 30},
		// 150000/50000 is three CPUs; 1.5g is docker's 1610612736 bytes.
		"quota-and-short": {ContainerOverrides: `{}`, CPULimitMillis: 3000, MemoryLimitBytes: 1610612736},
		"cpus-wins":       {ContainerOverrides: `{"docker_args":["--privileged"]}`, CPULimitMillis: 4000},
		// The field already states a limit: it stays, the option still goes;
		// -itm keeps its -it.
		"stated-already":  {ContainerOverrides: `{"docker_args":["-it"]}`, MemoryLimitBytes: 8 << 30},
		"nothing-to-move": {ContainerOverrides: `{"env":{"B":"2"},"docker_args":["--ipc=host","--cpuset-cpus","0-7"]}`},
		"template-memory": {TemplateSnapshot: `{"docker_args":["--cap-add=SYS_PTRACE"],"engine":"vllm","gpus":{"vendor":"nvidia","count":1},"memory_limit_bytes":34359738368,"shm_bytes":1024}`},
		// A snapshot written before the keys existed and with no limit to
		// move is left as it is: it reads 0, inherit.
		"old-snapshot": {TemplateSnapshot: `{"docker_args":["--cap-add=SYS_PTRACE"],"engine":"vllm","shm_bytes":1024}`},
	} {
		if got := readLimitsRow(t, db, name); got != want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
		}
	}
	for name, want := range map[string]struct {
		args        string
		cpu, memory int64
	}{
		"spec-memory": {`["--cap-add=SYS_PTRACE"]`, 0, 96 << 30},
		"spec-cpus":   {`[]`, 8000, 0},
		"spec-plain":  {`["--cap-add=SYS_NICE"]`, 0, 0},
	} {
		if args, cpu, memory := readSpecLimits(t, db, name); args != want.args || cpu != want.cpu || memory != want.memory {
			t.Errorf("%s: args %s cpu %d memory %d, want %+v", name, args, cpu, memory, want)
		}
	}
	// What has no field is named in the log with the layer and the row.
	for _, line := range []string{
		`name=quota-and-short arg="--memory-swap=-1"`,
		`name=quota-and-short arg="--memory-reservation=8g"`,
		`name=cpus-wins arg="--cpu-quota=200000"`,
		`name=cpus-wins arg="--memory=lots"`,
	} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("log lacks %q:\n%s", line, logs.String())
		}
	}
	var marker SchemaMigration
	if err := db.First(&marker, 262).Error; err != nil || marker.Name != "container_limits_out_of_docker_args" {
		t.Fatalf("marker = %+v err=%v", marker, err)
	}
	// Run again, with and without the marker: there is nothing left to move.
	before := readLimitsRow(t, db, "cpus-and-memory")
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM schema_migrations WHERE version = 262").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, []migration{m}); err != nil {
		t.Fatal(err)
	}
	if got := readLimitsRow(t, db, "cpus-and-memory"); got != before {
		t.Fatalf("a second run changed the row: %+v", got)
	}
}

// A failure part way leaves every row and the marker as they were.
func TestContainerLimitsMigrationRollsBack(t *testing.T) {
	db := openLimitsMigrationDB(t)
	limitsMigrationFixture(t, db)
	m := migrationByVersion(t, 262)
	injected := errors.New("injected container limits failure")
	failing := migration{Version: m.Version, Name: m.Name, Apply: func(tx *gorm.DB) error {
		if err := m.Apply(tx); err != nil {
			return err
		}
		return injected
	}}
	if err := migrateDB(db, []migration{failing}); !errors.Is(err, injected) {
		t.Fatalf("err = %v", err)
	}
	if got := readLimitsRow(t, db, "cpus-and-memory"); got.CPULimitMillis != 0 || !strings.Contains(got.ContainerOverrides, "--cpus=2.5") {
		t.Fatalf("rolled back row = %+v", got)
	}
	if args, _, memory := readSpecLimits(t, db, "spec-memory"); memory != 0 || !strings.Contains(args, "96g") {
		t.Fatalf("rolled back spec = %s %d", args, memory)
	}
	if countMarkers(t, db, m.Name) != 0 {
		t.Fatal("the marker outlived the rollback")
	}
}
