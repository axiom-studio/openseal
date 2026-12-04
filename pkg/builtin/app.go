package builtin

import (
	"strconv"

	"github.com/axiom-studio/openseal/pkg/appproject"
	"github.com/axiom-studio/openseal/pkg/skill"
)

// Artifact types the project tools emit. A site is a website made in a chat
// (save_site), published as a public_site snapshot (publish_site). An app is
// an agent's own interactive view (save_app): it belongs to the agent, is
// private to whoever can use the agent and is never published.
const (
	AppArtifactType        = appproject.AppArtifactType
	SiteArtifactType       = appproject.SiteArtifactType
	PublicSiteArtifactType = appproject.PublicSiteArtifactType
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

// projectData is how both kinds keep data that changes, said once for both
// save tools.
const projectData = "Data that changes over time or grows goes in its database, never in its source files: declare tables in schema.sql (applied on save), write rows with the database tool and read them in the code with useQuery."

var projectTitle = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 300, "description": "Its name; kept from the last save when omitted."}

func projectActions() map[string]skill.Action {
	return map[string]skill.Action{
		SaveSite: {Name: SaveSite,
			Description: "Build the website in a directory of this chat's files under sites/, such as sites/garden (its src/App.tsx exports the default App component); link the directory in your answer to show it live. Each save is a new version the person can view, undo, download and publish. Build errors come back so you can fix the files and save again. " +
				"A site has its own design: write its CSS, fonts and colours as the site needs, and import any packages. " + projectData,
			InputSchema: object([]interface{}{"path"}, map[string]interface{}{
				"path":  chatPath("The site's directory, such as sites/garden."),
				"title": projectTitle,
			}),
			OutputSchema: object([]interface{}{"artifactRefs", "siteId", "path", "previewPath"}, map[string]interface{}{
				"artifactRefs": artifactRefs, "siteId": map[string]interface{}{"type": "string", "pattern": SiteIDPattern},
				"path": map[string]interface{}{"type": "string"}, "previewPath": map[string]interface{}{"type": "string"},
			}),
			SideEffect: skill.SideEffectWrite, Risk: skill.RiskLevelWrite, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}, EmittedArtifactTypes: []string{SiteArtifactType}},
		PublishSite: {Name: PublishSite,
			Description: "Publish the last saved version of a site at a stable public internet address. Later saves stay private until it is published again. Only when the user asks for a public link.",
			InputSchema: object([]interface{}{"siteId"}, map[string]interface{}{
				"siteId": map[string]interface{}{"type": "string", "pattern": SiteIDPattern, "description": "The site's id, as save_site returned it."},
			}),
			OutputSchema: object([]interface{}{"artifactRefs", "publicPath"}, map[string]interface{}{"artifactRefs": artifactRefs, "publicPath": map[string]interface{}{"type": "string"}}),
			SideEffect:   skill.SideEffectExternal, Risk: skill.RiskLevelExternal, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}, EmittedArtifactTypes: []string{PublicSiteArtifactType}},
		SaveApp: {Name: SaveApp,
			Description: "Save one of your apps: an interactive view of your own for working with you, such as a dashboard, tracker or tool. Its source is apps/<name>/ in this chat's files (src/App.tsx exports the default App component); link the directory in your answer to show it live. " +
				"The app belongs to you, not to this chat: the same name is the same app in every chat with you, everyone who can use you has it, it goes along when you are shared, and it is never published. The first save adds it to your apps; each save is a new version. Build errors come back so you can fix the files and save again. " +
				"Build screens from the @openseal/app/ui components first (Page, Header, Section, Board, Card, Sheet, Tabs, Table, Timeline, Chart, Stat, Badge, Chip, Button, Empty, Markdown, Note, LiveBrowser); draw your own (CSS, SVG, canvas) only for what the kit lacks, using its --seal-* CSS variables. " +
				"The app follows the space's look, light or dark: never hard-code colours or fonts, never use accent side stripes or tinted callout boxes, and show text you write through Markdown or Note. " + projectData,
			InputSchema: object([]interface{}{"path"}, map[string]interface{}{
				"path": map[string]interface{}{"type": "string", "pattern": `^/?apps/[a-z0-9][a-z0-9-]{0,39}/?$`,
					"description": "apps/<name>, where name is 1-40 lowercase letters, digits and dashes, such as apps/tracker."},
				"title": projectTitle,
			}),
			OutputSchema: object([]interface{}{"artifactRefs", "appId", "path", "appPath"}, map[string]interface{}{
				"artifactRefs": artifactRefs, "appId": map[string]interface{}{"type": "string", "pattern": AppIDPattern},
				"path":    map[string]interface{}{"type": "string"},
				"appPath": map[string]interface{}{"type": "string", "description": "Where people open the app with you: /agents/{agentId}/apps/{appId}."},
			}),
			SideEffect: skill.SideEffectWrite, Risk: skill.RiskLevelWrite, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}, EmittedArtifactTypes: []string{AppArtifactType}},
		OpenApp: {Name: OpenApp,
			Description: "Bring the latest saved source of one of your apps into this chat's files at apps/<name>/, so you can change it here and save it with save_app. Call it before editing an app this chat doesn't have yet. When this chat already has that version, nothing changes.",
			InputSchema: object([]interface{}{"appId"}, map[string]interface{}{
				"appId": map[string]interface{}{"type": "string", "pattern": AppIDPattern, "description": "One of your apps' ids."},
			}),
			OutputSchema: object([]interface{}{"appId", "path", "version"}, map[string]interface{}{
				"appId": map[string]interface{}{"type": "string", "pattern": AppIDPattern}, "path": map[string]interface{}{"type": "string"},
				"version": map[string]interface{}{"type": "integer", "minimum": 1},
			}),
			SideEffect: skill.SideEffectWrite, Risk: skill.RiskLevelWrite, Idempotency: skill.IdempotencyRequired,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1}},
		Database: databaseAction(),
	}
}

// databaseAction reads and writes an app's or a site's database: the one
// SQLite database of the project for the person the run is for. The host
// scopes it to projects this run may use and records every statement in the
// call.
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
		Description: "Read and write an app's or a site's database (SQLite). Each person who uses one has their own database; this works on the one for the person you are working for. Tables come from its schema.sql, applied by save_app or save_site. " +
			"operation query runs one SELECT and returns at most " + strconv.Itoa(MaximumDatabaseRows) + " rows (truncated says more matched; filter, aggregate or page with LIMIT/OFFSET in SQL). " +
			"operation exec runs one or more statements (INSERT, UPDATE, DELETE, INSERT ... ON CONFLICT DO UPDATE) in one transaction: all apply or none; the app updates as soon as it commits. " +
			"operation schema lists the tables and their columns. Bind values with ? and params instead of writing them into the SQL; params work only with a single statement. Never change tables here: change schema.sql with a new migration and save again.",
		InputSchema: object([]interface{}{"appId", "operation"}, map[string]interface{}{
			"appId":     map[string]interface{}{"type": "string", "pattern": appproject.ProjectIDPattern, "description": "The app's or site's id, as save_app or save_site returned it."},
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
