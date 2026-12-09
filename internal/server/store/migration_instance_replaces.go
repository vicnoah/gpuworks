package store

import "gorm.io/gorm"

// instanceReplacesColumn is instances.replaces_instance as migration 301
// adds it.
type instanceReplacesColumn struct {
	ReplacesInstance string `gorm:"size:64;not null;default:''"`
}

func (instanceReplacesColumn) TableName() string { return "instances" }

// addInstanceReplaces adds which instance on a draining node an instance
// was started to take over from (Instance.ReplacesInstance). Existing rows
// replace none: a drain under way at the upgrade starts the replacement it
// still needs, judged in full when its tenant is already past a limit.
func addInstanceReplaces(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Instance{}) || db.Migrator().HasColumn(&instanceReplacesColumn{}, "ReplacesInstance") {
		return nil
	}
	return db.Migrator().AddColumn(&instanceReplacesColumn{}, "ReplacesInstance")
}
