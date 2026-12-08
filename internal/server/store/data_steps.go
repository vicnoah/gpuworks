package store

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// DataStep records that a one-time data step ran on this database: a rewrite
// of stored rows at server start whose decision needs a domain package store
// cannot import, so it cannot be a schema migration. The row is written in
// the same transaction as the step's own writes; once it is there, startup
// does not run the step or read anything for it again. Whether a step ran
// cannot be told from the rows it rewrites (a row it left as stored looks
// the same as one it never judged), which is why it is recorded.
//
// Ownership: platform.
type DataStep struct {
	Name   string    `gorm:"primaryKey;size:64"`
	DoneAt time.Time `gorm:"not null"`
}

// DataStepPriorityScheduling stores the priority scheduling switch off on
// deployments whose launch never ran with it
// (deployment.TurnOffUnrunPriorityScheduling).
const DataStepPriorityScheduling = "priority_scheduling_runs"

// DataStepDone reports whether the named data step ran on this database.
func (s *Store) DataStepDone(name string) (bool, error) {
	var row DataStep
	err := s.db.Where("name = ?", name).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

// runDataStep applies a step's writes and records it done in one
// transaction: either both are there or neither. A step another completer
// already recorded is a no-op: its record is read inside the transaction,
// so a start that judged the rows before the first one committed neither
// writes again nor fails; ran reports whether this call did the work.
func (s *Store) runDataStep(name string, apply func(tx *gorm.DB) error) (ran bool, err error) {
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var recorded int64
		if err := tx.Model(&DataStep{}).Where("name = ?", name).Count(&recorded).Error; err != nil {
			return err
		}
		if recorded > 0 {
			return nil
		}
		if err := apply(tx); err != nil {
			return err
		}
		ran = true
		return recordDataStep(tx, name)
	})
	return ran && err == nil, err
}

func recordDataStep(tx *gorm.DB, name string) error {
	return tx.Create(&DataStep{Name: name, DoneAt: time.Now().UTC()}).Error
}
