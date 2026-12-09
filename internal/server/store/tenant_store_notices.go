package store

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The tenant handle on the notice bell's read marks (ADR 0099 decisions 1
// and 2): notice_reads is a child table of users, so a mark belongs to its
// account's tenant. Each method reads the account in the tenant first, so an
// account of another tenant has no marks here and cannot be marked; the
// retention of marks whose notice is gone is across tenants
// (DeleteNoticeReadsExcept).

// noticeReadsOf is db on the read marks of account userID, an account this
// handle read in its tenant: the dynamic check reads the account again and
// refuses one of another tenant (ADR 0099 decision 2).
func noticeReadsOf(db *gorm.DB, userID uint) *gorm.DB {
	return db.Model(&NoticeRead{}).Where("user_id = ?", userID)
}

// hasAccount reports whether userID is an account of the tenant, disabled
// or not.
func (t *TenantStore) hasAccount(userID uint) (bool, error) {
	var u User
	err := t.users(t.reader()).Select("id").Where("id = ?", userID).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

// NoticeReads lists the notices account userID of the tenant has read; an
// account of another tenant has none here.
func (t *TenantStore) NoticeReads(userID uint) (map[string]bool, error) {
	ok, err := t.hasAccount(userID)
	if err != nil || !ok {
		return map[string]bool{}, err
	}
	var ids []string
	if err := noticeReadsOf(t.reader(), userID).Pluck("notice_id", &ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// MarkNoticesRead records that account userID of the tenant has read the
// notices; marking one again keeps the first time. An account that is not
// the tenant's is ErrNotFound, and nothing is marked.
func (t *TenantStore) MarkNoticesRead(userID uint, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	ok, err := t.hasAccount(userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	rows := make([]NoticeRead, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, NoticeRead{UserID: userID, NoticeID: id, ReadAt: at.UTC()})
	}
	return t.db().Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
}
