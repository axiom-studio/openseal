package appproject

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// SchemaFile holds an app's database schema as ordered migrations. It is the
// only .sql file an app may contain.
//
// Each migration starts with a marker line and runs until the next marker:
//
//	-- migration: 1
//	CREATE TABLE item (id INTEGER PRIMARY KEY, title TEXT NOT NULL);
//
//	-- migration: 2
//	ALTER TABLE item ADD COLUMN done INTEGER NOT NULL DEFAULT 0;
//
// Numbers start at 1 and go up by one. Only blank lines and "--" comments
// may come before the first marker. A migration, once applied to a database,
// is never edited: the host compares each applied migration's checksum and
// refuses a save that changed one, so a change is always a new migration.
// This package only reads the file; the host runs the SQL.
const SchemaFile = "schema.sql"

// MaximumMigrations bounds the migrations in SchemaFile.
const MaximumMigrations = 500

var migrationMarker = regexp.MustCompile(`^--\s*migration:\s*(\S+)\s*$`)

// Migration is one numbered step of an app's database schema.
type Migration struct {
	Number int
	SQL    string
	// Checksum is the sha256 of SQL, so the host can tell an applied
	// migration was edited.
	Checksum string
}

// ParseSchema reads SchemaFile content into its migrations in order. Every
// problem is reported in words an Agent can act on.
func ParseSchema(content string) ([]Migration, error) {
	var (
		migrations []Migration
		reasons    []string
		body       []string
		current    = -1
	)
	finish := func() {
		if current < 0 {
			return
		}
		sql := strings.TrimSpace(strings.Join(body, "\n"))
		if sql == "" {
			reasons = append(reasons, fmt.Sprintf("%s migration %d has no SQL", SchemaFile, current))
		}
		sum := sha256.Sum256([]byte(sql))
		migrations = append(migrations, Migration{Number: current, SQL: sql, Checksum: "sha256:" + hex.EncodeToString(sum[:])})
		body = nil
	}
	for index, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if match := migrationMarker.FindStringSubmatch(trimmed); match != nil {
			finish()
			number, err := strconv.Atoi(match[1])
			want := len(migrations) + 1
			if err != nil || number != want {
				reasons = append(reasons, fmt.Sprintf("%s line %d: expected \"-- migration: %d\"; migrations are numbered 1, 2, 3 in order", SchemaFile, index+1, want))
				number = want
			}
			current = number
			continue
		}
		if current < 0 {
			if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
				reasons = append(reasons, fmt.Sprintf("%s line %d: SQL before the first \"-- migration: 1\" line", SchemaFile, index+1))
			}
			continue
		}
		body = append(body, line)
	}
	finish()
	if len(migrations) == 0 && len(reasons) == 0 {
		reasons = append(reasons, SchemaFile+" has no migrations; start it with \"-- migration: 1\"")
	}
	if len(migrations) > MaximumMigrations {
		reasons = append(reasons, fmt.Sprintf("%s may have at most %d migrations", SchemaFile, MaximumMigrations))
	}
	if len(reasons) > 0 {
		return nil, invalid(reasons...)
	}
	return migrations, nil
}

// Migrations returns the project's database migrations, or none when it has
// no SchemaFile.
func (p Project) Migrations() ([]Migration, error) {
	content, ok := p.Files[SchemaFile]
	if !ok {
		return nil, nil
	}
	return ParseSchema(content)
}
