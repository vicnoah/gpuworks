package cli

import (
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// handoverNewerBuildEnv makes a serve child a newer build than the one the
// cluster was installed with: it carries an extension module whose one
// migration the database does not have yet, so the member reports a longer
// migration list and the cluster upgrades through the maintenance window, as
// it does for a release with migrations.
const handoverNewerBuildEnv = "GPUWORKS_HANDOVER_NEWER_BUILD"

func handoverNewerBuild() app.Extensions {
	return app.Extensions{Modules: []app.Module{handoverMigrationModule{}}}
}

// handoverMigrationModule is a module with one table of its own and nothing
// else.
type handoverMigrationModule struct{}

func (handoverMigrationModule) Name() string { return "handover" }

func (handoverMigrationModule) Migrations() store.MigrationSet {
	return store.MigrationSet{Namespace: "handover", TablePrefix: "ee_handover_", Migrations: []store.Migration{{
		Version: 1, Name: "marks",
		Apply: func(tx *gorm.DB) error {
			return tx.Exec("CREATE TABLE ee_handover_marks (id INTEGER PRIMARY KEY)").Error
		},
	}}}
}
