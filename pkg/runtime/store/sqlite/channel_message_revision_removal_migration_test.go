package sqlite

import (
	"path/filepath"
	"testing"
)

// A database opened by a store that revised messages in place has
// channel_messages.revision and its index; opening it drops both.
func TestSQLiteMigrationDropsChannelMessageRevisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revisions.db")
	store, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	db := openTestSQLiteDB(t, path)
	for _, statement := range []string{
		`ALTER TABLE channel_messages ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX idx_channel_messages_revision ON channel_messages(scope_kind, scope_id, conversation_id, revision) WHERE revision > 0`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if exists, err := sqliteColumnExists(db, "channel_messages", "revision"); err != nil || exists {
		t.Fatalf("revision column exists = %v, %v", exists, err)
	}
	var indexes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_channel_messages_revision'`).Scan(&indexes); err != nil || indexes != 0 {
		t.Fatalf("revision indexes = %d, %v", indexes, err)
	}
}
