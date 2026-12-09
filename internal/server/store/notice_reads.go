package store

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

// NoticeRead records that a user has read a notice of the console's notice
// bell (a publisher's notice or the installation's own). It is the one fact
// about notices kept: the notices themselves are fetched again from the
// distribution channel, and a mark whose notice is gone is removed by
// DeleteNoticeReadsExcept.
//
// Ownership: tenant, from User.
type NoticeRead struct {
	UserID   uint      `gorm:"primaryKey;autoIncrement:false"`
	NoticeID string    `gorm:"primaryKey;size:64"`
	ReadAt   time.Time `gorm:"not null"`
}

// createNoticeReads adds the notice read marks table.
func createNoticeReads(db *gorm.DB) error {
	return db.AutoMigrate(&NoticeRead{})
}

// DeleteNoticeReadsExcept removes the read marks of every notice not in
// keep, once the channel no longer serves it. Notices are the
// installation's, so the marks go in every tenant: retention through the
// cross-tenant handle (ADR 0099 decision 6). Reading and marking are the
// tenant handle's (tenant_store_notices.go).
func (s *Store) DeleteNoticeReadsExcept(keep []string) error {
	q := acrossTenants(s.db).db.Where("1 = 1")
	if len(keep) > 0 {
		q = acrossTenants(s.db).db.Where("notice_id NOT IN ?", keep)
	}
	return q.Delete(&NoticeRead{}).Error
}

// UsageReportLastDay is the UTC day (YYYY-MM-DD) of the last usage report
// delivered, or of the day before the program started; "" before either.
func (s *Store) UsageReportLastDay() (string, error) {
	raw, err := s.LookupSetting(SettingUsageReportLastDay)
	if err != nil || raw == "" {
		return "", err
	}
	day, err := decodeUsageReportLastDay(raw)
	if err != nil {
		return "", nil //nolint:nilerr // An invalid optional last-report marker is treated as not yet reported.
	}
	return day, nil
}

// SetUsageReportLastDay records the last day reported.
func (s *Store) SetUsageReportLastDay(day string) error {
	raw, err := json.Marshal(day)
	if err != nil {
		return err
	}
	return s.SetSetting(SettingUsageReportLastDay, string(raw))
}

// FleetVendors lists the accelerator vendors the fleet's nodes have, from
// the gpu_vendor index.
func (s *Store) FleetVendors() ([]string, error) {
	var vendors []string
	err := s.reader().Model(&Node{}).Distinct("gpu_vendor").Where("gpu_vendor <> ''").Order("gpu_vendor").Pluck("gpu_vendor", &vendors).Error
	return vendors, err
}
