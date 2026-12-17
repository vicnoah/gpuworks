package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// DebugSessionRecord is a debug session as every member can read it: that it
// was opened, by whom and until when, and how it ended. The session itself
// (its server log, the recorded requests, the nodes' part and its manifest)
// stays on the member that ran it (diagnostics.Manager). The row is written
// before the session starts collecting, so the term that follows one that
// was cut off, possibly on another member, finds it open and ends it (ADR
// 0109 decision 2, the term handover amendment).
//
// Ownership: platform.
type DebugSessionRecord struct {
	ID        string    `gorm:"primaryKey;size:64"`
	StartedBy string    `gorm:"size:255;not null;default:''"`
	StartedAt time.Time `gorm:"not null;index"`
	Until     time.Time `gorm:"not null"`
	// Ended is why the session ended (diagnostics: deadline, size_limit,
	// stopped, leader_change or server_stopped); empty while it is open.
	Ended   string `gorm:"size:32;not null;default:''"`
	EndedAt *time.Time
}

func createDebugSessionRecords(db *gorm.DB) error {
	return db.AutoMigrate(&DebugSessionRecord{})
}

// debugSessionRecordsKept is how many records stay: the console shows the
// last one, and a session's files are kept for a week.
const debugSessionRecordsKept = 100

// OpenDebugSession records that a debug session opens, and drops the
// oldest records beyond the ones kept.
func (s *Store) OpenDebugSession(ctx context.Context, rec DebugSessionRecord) error {
	rec.StartedAt, rec.Until, rec.Ended, rec.EndedAt = rec.StartedAt.UTC(), rec.Until.UTC(), "", nil
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		keep := tx.Model(&DebugSessionRecord{}).Select("id").Order("started_at DESC, id DESC").Limit(debugSessionRecordsKept)
		return tx.Where("id NOT IN (?)", keep).Delete(&DebugSessionRecord{}).Error
	})
}

// EndDebugSession records how an open session ended; a session already
// ended keeps the reason it ended with.
func (s *Store) EndDebugSession(ctx context.Context, id, reason string, at time.Time) error {
	at = at.UTC()
	return s.db.WithContext(ctx).Model(&DebugSessionRecord{}).Where("id = ? AND ended = ''", id).
		Updates(map[string]any{"ended": reason, "ended_at": &at}).Error
}

// EndOpenDebugSessions ends every session still recorded open except the
// one named keep (empty keeps none), with reason, and says which it ended:
// sessions an earlier leadership term was running when it was cut off.
func (s *Store) EndOpenDebugSessions(ctx context.Context, keep, reason string, at time.Time) ([]string, error) {
	at = at.UTC()
	var ended []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := tx.Model(&DebugSessionRecord{}).Where("ended = '' AND id <> ?", keep)
		if err := q.Order("id").Pluck("id", &ended).Error; err != nil || len(ended) == 0 {
			return err
		}
		return tx.Model(&DebugSessionRecord{}).Where("id IN ?", ended).
			Updates(map[string]any{"ended": reason, "ended_at": &at}).Error
	})
	if err != nil {
		return nil, err
	}
	return ended, nil
}

// LastDebugSession is the record of the most recently opened session.
func (s *Store) LastDebugSession(ctx context.Context) (DebugSessionRecord, bool, error) {
	var rec DebugSessionRecord
	err := s.reader().WithContext(ctx).Order("started_at DESC, id DESC").First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return DebugSessionRecord{}, false, nil
	}
	return rec, err == nil, err
}
