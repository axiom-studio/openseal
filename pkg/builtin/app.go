package builtin

import (
	"strconv"

	"github.com/axiom-studio/openseal/pkg/appproject"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// Artifact types an app emits: the private, editable project and the public
// snapshot made by publish_app. A site is the same project owned by a chat;
// save_app and publish_app still write the app types until the switch.
const (
	AppArtifactType          = appproject.AppArtifactType
	PublishedAppArtifactType = appproject.PublishedAppArtifactType
	SiteArtifactType         = appproject.SiteArtifactType
	PublicSiteArtifactType   = appproject.PublicSiteArtifactType
	// AppIDPattern matches host-assigned app identifiers.
	AppIDPattern = appproject.AppIDPattern
	// SiteIDPattern matches host-assigned site identifiers.
	SiteIDPattern = appproject.SiteIDPattern
	// MaximumDatabaseRows is the most rows one database query returns; the result
	// says when more matched.
	MaximumDatabaseRows = 200
	// MaximumDatabaseSQLBytes bounds the SQL text of one database call.
	MaximumDatabaseSQLBytes = 64 * 1024
	// MaximumDatabaseParams bounds the bound parameters of one database call.
	MaximumDatabaseParams = 100
)

// Operations of database.
const (
	DatabaseQuery  = "query"
	DatabaseExec   = "exec"
	DatabaseSchema = "schema"
)

func appActions() map[string]skill.Action {
	appPath := chatPath("The app's directory, such as apps/tracker.")
	return map[string]skill.Action{
		SaveApp: {Name: SaveApp,
			Description: "Build the app in a directory of this chat's files (its src/App.tsx exports the default App component); link the directory in your answer to show it live. Each save is a new version the person can view, undo, download and publish. Build errors come back so you can fix the files and save again. " +
				"Build screens from the @openseal/app/ui components (Page, Header, Section, Board, Card, Sheet, Tabs, Table, Timeline, Chart, Stat, Badge, Chip, Button, Empty, Markdown, Note), with plain CSS only for what the kit lacks, using its --seal-* CSS variables. " +
				"The app follows the space's look, light or dark: never hard-code colours or fonts, never use accent side stripes or tinted callout boxes, and show text you write through Markdown or Note. " +
				"Data that changes over time or grows goes in the app's database, never in its source files: declare tables in schema.sql (applied on save), write rows with the database tool and read them in the app with useQuery.",
			InputSchema: object([]interface{}{"path"}, map[string]interface{}{
				"path":  appPath,
				"title": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 300, "description": "The app's name; kept from the last save when omitted."},
			}),
			OutputSchema: object([]interface{}{"artifactRefs", "appId", "path", "previewPath"}, map[string]interface{}{
				// removal: apps-sites contract. A migrated project saves as a
				// site until save_site exists; then this is AppIDPattern.
				"artifactRefs": artifactRefs, "appId": map[string]interface{}{"type": "string", "pattern": appproject.ProjectIDPattern},
				"path": map[string]interface{}{"type": "string"}, "previewPath": map[string]interface{}{"type": "string"},
			}),
			SideEffect: skill.SideEffectWrite, Risk: skill.RiskLevelWrite, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}, EmittedArtifactTypes: []string{AppArtifactType}},
		Database: databaseAction(),
		PublishApp: {Name: PublishApp,
			Description:  "Publish the last saved version of the app in a directory at a stable public internet address. Later saves stay private until it is published again. Only when the user asks for a public link.",
			InputSchema:  object([]interface{}{"path"}, map[string]interface{}{"path": appPath}),
			OutputSchema: object([]interface{}{"artifactRefs", "publicPath"}, map[string]interface{}{"artifactRefs": artifactRefs, "publicPath": map[string]interface{}{"type": "string"}}),
			SideEffect:   skill.SideEffectExternal, Risk: skill.RiskLevelExternal, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}, EmittedArtifactTypes: []string{PublishedAppArtifactType}},
	}
}

// databaseAction reads and writes an app's database: the one SQLite database of
// the app for the person the run is for. The host scopes it to apps this run
// may use and records every statement in the call.
func databaseAction() skill.Action {
	value := map[string]interface{}{"type": []interface{}{"string", "number", "boolean", "null"}}
	column := object([]interface{}{"name", "type", "notNull", "primaryKey"}, map[string]interface{}{
		"name": map[string]interface{}{"type": "string"}, "type": map[string]interface{}{"type": "string"},
		"notNull": map[string]interface{}{"type": "boolean"}, "primaryKey": map[string]interface{}{"type": "boolean"},
	})
	table := object([]interface{}{"name", "columns"}, map[string]interface{}{
		"name": map[string]interface{}{"type": "string"}, "columns": map[string]interface{}{"type": "array", "items": column},
	})
	return skill.Action{Name: Database,
		Description: "Read and write an app's database (SQLite). Each person who uses an app has their own database; this works on the one for the person you are working for. Tables come from the app's schema.sql, applied by save_app. " +
			"operation query runs one SELECT and returns at most " + strconv.Itoa(MaximumDatabaseRows) + " rows (truncated says more matched; filter, aggregate or page with LIMIT/OFFSET in SQL). " +
			"operation exec runs one or more statements (INSERT, UPDATE, DELETE, INSERT ... ON CONFLICT DO UPDATE) in one transaction: all apply or none; the app updates as soon as it commits. " +
			"operation schema lists the tables and their columns. Bind values with ? and params instead of writing them into the SQL; params work only with a single statement. Never change tables here: change schema.sql with a new migration and save_app.",
		InputSchema: object([]interface{}{"appId", "operation"}, map[string]interface{}{
			// removal: apps-sites contract. Takes a site id here until sites
			// have their own field; then this is AppIDPattern.
			"appId":     map[string]interface{}{"type": "string", "pattern": appproject.ProjectIDPattern, "description": "The app's id, as save_app returned it."},
			"operation": map[string]interface{}{"type": "string", "enum": []interface{}{DatabaseQuery, DatabaseExec, DatabaseSchema}},
			"sql":       map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumDatabaseSQLBytes, "description": "Required for query and exec."},
			"params":    map[string]interface{}{"type": "array", "maxItems": MaximumDatabaseParams, "items": value, "description": "Values for the ? placeholders, in order."},
		}),
		OutputSchema: object([]interface{}{"operation"}, map[string]interface{}{
			"operation": map[string]interface{}{"type": "string", "enum": []interface{}{DatabaseQuery, DatabaseExec, DatabaseSchema}},
			"columns":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "query: column names, in the order of each row's values."},
			"rows":      map[string]interface{}{"type": "array", "maxItems": MaximumDatabaseRows, "items": map[string]interface{}{"type": "array", "items": value}},
			"truncated": map[string]interface{}{"type": "boolean", "description": "query: more rows matched than were returned."},
			"changes":   map[string]interface{}{"type": "integer", "minimum": 0, "description": "exec: rows inserted, updated or deleted."},
			"tables":    map[string]interface{}{"type": "array", "items": table},
		}),
		SideEffect: skill.SideEffectWrite, Risk: skill.RiskLevelWrite, Idempotency: skill.IdempotencyRequired,
		Retry: skill.ActionRetryPolicy{MaxAttempts: 1}}
}
