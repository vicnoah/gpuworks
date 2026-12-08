package dto

import "time"

// A DTO's json name is a struct tag, not a read; setting a field by key is
// not a selector.
type User struct {
	DisabledAt *time.Time `json:"disabled_at"`
}

func build(t *time.Time) User { return User{DisabledAt: t} }
