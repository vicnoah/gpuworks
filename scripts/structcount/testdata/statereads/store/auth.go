package store

// Each of these is a read outside the refusal file: a field selector, two on
// one line, a column in SQL text, in a Select argument and in a raw string.
func check(u User) bool { return u.DisabledAt != nil }

func both(u, v User) bool { return u.LockedUntil != nil && v.LockReason != nil }

func where() string { return "role = ? AND disabled_at IS NULL" }

func sel() []string { return []string{"id", "lock_reason"} }

func raw() string { return `SELECT locked_at FROM users` }

// A word that only contains a column name is not the column.
func other() string { return "was_disabled_at_boot" }

// A condition written as a literal of the entity is a read too, by value
// or by pointer.
func cond() any { return User{LockReason: nil} }

func condPtr() any { return &User{DisabledAt: nil} }

// GORM takes the field's Go name for the column.
func byFieldName() []string { return []string{"id", "LockedUntil"} }
