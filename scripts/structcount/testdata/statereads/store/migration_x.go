package store

func migrate() string { return "ALTER TABLE users ADD COLUMN locked_until datetime" }
