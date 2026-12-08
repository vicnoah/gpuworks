package store

// The refusal function's own file reads the state freely.
func refusal(u User) bool { return u.DisabledAt != nil || u.LockedAt != nil }

func floor() string { return "disabled_at IS NULL AND locked_at IS NULL" }
