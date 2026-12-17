package store

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/displayname"
)

// MaxDisplayName is the longest display name in characters (ADR 0135
// decision 2), for the refusals that name the limit.
const MaxDisplayName = displayname.MaxRunes

// ErrDisplayNameInvalid: a display name is not valid UTF-8, is longer than
// MaxDisplayName characters once trimmed, or holds a control character.
var ErrDisplayNameInvalid = displayname.ErrInvalid

// ErrDisplayNameFromIdentitySource: the account is linked to an external
// identity, so its display name is the identity source's and the account
// cannot set its own (ADR 0135 decision 3).
var ErrDisplayNameFromIdentitySource = errors.New("the account's display name comes from its identity source")

// SetUserDisplayName sets the display name of the tenant's account id, as an
// administrator asks: any account, administrators and linked accounts
// included. "" (after trimming) clears it. A value outside the rule is
// ErrDisplayNameInvalid; an account of another tenant is ErrNotFound.
func (t *TenantStore) SetUserDisplayName(id uint, displayName string) (*User, error) {
	return t.setDisplayName(id, displayName, false)
}

// SetOwnDisplayName sets the display name of the tenant's account id for the
// account itself: only an account linked to no external identity may
// (ErrDisplayNameFromIdentitySource otherwise), judged in the writing
// transaction, so a link made a moment earlier is seen.
func (t *TenantStore) SetOwnDisplayName(id uint, displayName string) (*User, error) {
	return t.setDisplayName(id, displayName, true)
}

func (t *TenantStore) setDisplayName(id uint, displayName string, own bool) (*User, error) {
	clean, err := displayname.Clean(displayName)
	if err != nil {
		return nil, err
	}
	var u User
	err = t.db().Transaction(func(tx *gorm.DB) error {
		if err := t.users(tx).First(&u, id).Error; err != nil {
			return sessionLookupError(err)
		}
		if own {
			linked, err := t.hasLinks(tx, u.ID)
			if err != nil {
				return err
			}
			if linked {
				return ErrDisplayNameFromIdentitySource
			}
		}
		return t.writeDisplayNameTx(tx, &u, clean)
	})
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// MaySetOwnDisplayName reports whether the tenant's account id may set its
// own display name: it is linked to no external identity. /auth/me sends it
// to the console, which shows the entry by it alone.
func (t *TenantStore) MaySetOwnDisplayName(id uint) (bool, error) {
	linked, err := t.hasLinks(t.reader(), id)
	return !linked, err
}

// hasLinks reports whether the account id has an external identity, read
// in db (a transaction or the reader) by idx on user_identities.user_id.
func (t *TenantStore) hasLinks(db *gorm.DB, id uint) (bool, error) {
	var n int64
	if err := t.identities(db).Where("user_id = ?", id).Limit(1).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetLinkedAccountDisplayName sets the display name of the account linked to
// (source, subject), as a connector's directory sync asks (ADR 0135 decision
// 3). An administrator is ErrProtectedAccount, as for a rename, read in the
// writing transaction; an unchanged value is not written.
func (t *TenantStore) SetLinkedAccountDisplayName(source, subject, displayName string) (*User, error) {
	clean, err := displayname.Clean(displayName)
	if err != nil {
		return nil, err
	}
	var out *User
	err = t.db().Transaction(func(tx *gorm.DB) error {
		u, err := t.linkedAccountTx(tx, source, subject)
		if err != nil {
			return err
		}
		out = u
		return t.writeDisplayNameTx(tx, u, clean)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// writeDisplayNameTx writes clean, already through displayname.Clean, as u's
// display name in tx, and nothing when it is u's already.
func (t *TenantStore) writeDisplayNameTx(tx *gorm.DB, u *User, clean string) error {
	if u.DisplayName == clean {
		return nil
	}
	if err := t.updateUserTx(tx, u, map[string]any{"display_name": clean}, time.Now().UTC()); err != nil {
		return err
	}
	u.DisplayName = clean
	return nil
}
