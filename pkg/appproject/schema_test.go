package appproject

import (
	"strings"
	"testing"
)

func TestParseSchemaReadsNumberedMigrationsInOrder(t *testing.T) {
	content := "-- Item list.\n\n-- migration: 1\nCREATE TABLE item (id INTEGER PRIMARY KEY, title TEXT NOT NULL);\n\n" +
		"--migration:2\nALTER TABLE item ADD COLUMN done INTEGER NOT NULL DEFAULT 0;\nCREATE INDEX item_done ON item(done);\n"
	migrations, err := ParseSchema(content)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[0].Number != 1 || migrations[1].Number != 2 {
		t.Fatalf("migrations = %#v", migrations)
	}
	if migrations[0].SQL != "CREATE TABLE item (id INTEGER PRIMARY KEY, title TEXT NOT NULL);" || !strings.HasSuffix(migrations[1].SQL, "ON item(done);") {
		t.Fatalf("sql = %q / %q", migrations[0].SQL, migrations[1].SQL)
	}
	if !strings.HasPrefix(migrations[0].Checksum, "sha256:") || migrations[0].Checksum == migrations[1].Checksum {
		t.Fatalf("checksums = %s %s", migrations[0].Checksum, migrations[1].Checksum)
	}
	again, _ := ParseSchema(strings.Replace(content, "-- Item list.", "-- Renamed comment.", 1))
	if again[0].Checksum != migrations[0].Checksum {
		t.Fatal("a comment outside a migration changed its checksum")
	}
}

func TestParseSchemaRejectsMisnumberedEmptyOrStraySQL(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"only comments":    "-- nothing yet\n",
		"sql before first": "CREATE TABLE a (x);\n-- migration: 1\nCREATE TABLE b (x);",
		"starts at two":    "-- migration: 2\nCREATE TABLE a (x);",
		"skips a number":   "-- migration: 1\nCREATE TABLE a (x);\n-- migration: 3\nCREATE TABLE b (x);",
		"repeats a number": "-- migration: 1\nCREATE TABLE a (x);\n-- migration: 1\nCREATE TABLE b (x);",
		"not a number":     "-- migration: first\nCREATE TABLE a (x);",
		"empty migration":  "-- migration: 1\n\n-- migration: 2\nCREATE TABLE b (x);",
	}
	for name, content := range cases {
		if _, err := ParseSchema(content); !IsValidationError(err) {
			t.Errorf("%s: expected a validation error, got %v", name, err)
		}
	}
}

func TestProjectAcceptsOnlyAValidTopLevelSchemaFile(t *testing.T) {
	schema := "-- migration: 1\nCREATE TABLE item (id INTEGER PRIMARY KEY);\n"
	project, err := New("App", []File{{Path: Entry, Content: app}, {Path: SchemaFile, Content: schema}})
	if err != nil {
		t.Fatal(err)
	}
	if migrations, err := project.Migrations(); err != nil || len(migrations) != 1 {
		t.Fatalf("migrations = %#v, %v", migrations, err)
	}
	if migrations, err := starter(t).Migrations(); err != nil || migrations != nil {
		t.Fatalf("a project without %s has migrations %#v, %v", SchemaFile, migrations, err)
	}
	for name, file := range map[string]File{
		"nested schema":  {Path: "db/schema.sql", Content: schema},
		"other sql file": {Path: "seed.sql", Content: schema},
		"invalid schema": {Path: SchemaFile, Content: "CREATE TABLE item (id);"},
	} {
		if _, err := New("App", []File{{Path: Entry, Content: app}, file}); !IsValidationError(err) {
			t.Errorf("%s: expected a validation error, got %v", name, err)
		}
	}
}
