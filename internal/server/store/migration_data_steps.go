package store

import "gorm.io/gorm"

// addDataSteps creates data_steps (migration 256). On a database with no
// deployment stored with priority scheduling on there is nothing for the
// priority step to judge, so it is recorded done here and a fresh install
// never runs it.
func addDataSteps(db *gorm.DB) error {
	if err := db.AutoMigrate(&DataStep{}); err != nil {
		return err
	}
	// A database without deployments (or one from before the switch) has no
	// row stored on.
	if db.Migrator().HasTable(&Deployment{}) && db.Migrator().HasColumn(&Deployment{}, "PriorityScheduling") {
		var on int64
		if err := db.Model(&Deployment{}).Where("priority_scheduling = ?", true).Count(&on).Error; err != nil {
			return err
		}
		if on > 0 {
			return nil
		}
	}
	var recorded int64
	if err := db.Model(&DataStep{}).Where("name = ?", DataStepPriorityScheduling).Count(&recorded).Error; err != nil || recorded > 0 {
		return err
	}
	return recordDataStep(db, DataStepPriorityScheduling)
}
