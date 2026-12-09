package builtin

import (
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/skill"
)

func builtinContractCatalog(t *testing.T) (*skill.Catalog, *skill.Definition) {
	t.Helper()
	catalog := skill.NewCatalog()
	definition := SkillDefinition()
	if err := catalog.Register(t.Context(), definition); err != nil {
		t.Fatal(err)
	}
	return catalog, definition
}

func TestBuiltinContractVersionAdvancesPastPublishedVersions(t *testing.T) {
	var major, minor, patch int
	if n, err := fmt.Sscanf(SkillVersion, "%d.%d.%d", &major, &minor, &patch); err != nil || n != 3 {
		t.Fatalf("invalid built-in version: %q", SkillVersion)
	}
	if major < 1 || major == 1 && (minor < 5 || minor == 5 && patch <= 1) {
		t.Fatalf("new immutable contract must advance past published 1.5.1: %q", SkillVersion)
	}
}

func TestHistoryContractValidatesForwardCursorAndRejectsForeignFields(t *testing.T) {
	catalog, definition := builtinContractCatalog(t)
	for _, input := range []map[string]interface{}{{"afterSequence": 0, "limit": 2}, {"afterSequence": 17}, {"beforeSequence": 17}, {"afterSequence": 0, "conversationId": "another-chat"}} {
		if err := catalog.ValidateDefinitionInput(t.Context(), definition.ID, definition.Version, skill.DefinitionSourceIdentity(definition), ReadConversationHistory, input); err != nil {
			t.Fatalf("valid history page rejected: %#v, %v", input, err)
		}
	}
	for _, input := range []map[string]interface{}{{"afterSequence": -1}, {"afterSequence": 0, "limit": 11}, {"afterSequence": 0, "scope": "tenant:2"}} {
		if err := catalog.ValidateDefinitionInput(t.Context(), definition.ID, definition.Version, skill.DefinitionSourceIdentity(definition), ReadConversationHistory, input); err == nil {
			t.Fatalf("invalid history page accepted: %#v", input)
		}
	}
	bound := &skill.BoundAction{Definition: definition, Binding: &skill.Binding{}, Action: definition.Actions[ReadConversationHistory]}
	if err := catalog.ValidateOutput(t.Context(), bound, map[string]interface{}{"messages": []interface{}{}, "nextAfterSequence": 17}); err != nil {
		t.Fatalf("forward cursor rejected: %v", err)
	}
	for _, output := range []map[string]interface{}{{"messages": []interface{}{}, "nextAfterSequence": 0}, {"messages": []interface{}{}, "conversationId": "another-chat"}} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err == nil {
			t.Fatalf("invalid history result accepted: %#v", output)
		}
	}
}

func TestFileToolContractsTakePathsAndRejectForeignInput(t *testing.T) {
	catalog, definition := builtinContractCatalog(t)
	appID := "app-" + strings.Repeat("a", 64)
	cases := []struct {
		name   string
		action string
		input  map[string]interface{}
		valid  bool
	}{
		{"save app", SaveApp, map[string]interface{}{"path": "apps/tracker", "title": "Tracker"}, true},
		{"save app with a trailing slash", SaveApp, map[string]interface{}{"path": "apps/plant-log/"}, true},
		{"save app without a path", SaveApp, map[string]interface{}{"title": "Tracker"}, false},
		{"save app outside apps", SaveApp, map[string]interface{}{"path": "sites/tracker"}, false},
		{"save app nested", SaveApp, map[string]interface{}{"path": "apps/tracker/src"}, false},
		{"save app with an upper case name", SaveApp, map[string]interface{}{"path": "apps/Tracker"}, false},
		{"save app with foreign field", SaveApp, map[string]interface{}{"path": "apps/tracker", "provider": "caller-chosen"}, false},
		{"save site", SaveSite, map[string]interface{}{"path": "sites/garden", "title": "Garden"}, true},
		{"publish site", PublishSite, map[string]interface{}{"siteId": "site-" + strings.Repeat("a", 64)}, true},
		{"publish site by path", PublishSite, map[string]interface{}{"path": "sites/garden"}, false},
		{"publish an app", PublishSite, map[string]interface{}{"siteId": appID}, false},
		{"open app", OpenApp, map[string]interface{}{"appId": appID}, true},
		{"open a site", OpenApp, map[string]interface{}{"appId": "site-" + strings.Repeat("a", 64)}, false},
		{"site database", Database, map[string]interface{}{"appId": "site-" + strings.Repeat("a", 64), "operation": "schema"}, true},
		{"query", Database, map[string]interface{}{"appId": appID, "operation": "query", "sql": "SELECT * FROM item WHERE done = ?", "params": []interface{}{0}}, true},
		{"exec", Database, map[string]interface{}{"appId": appID, "operation": "exec", "sql": "INSERT INTO item (title) VALUES ('a'); INSERT INTO item (title) VALUES ('b');"}, true},
		{"exec with mixed params", Database, map[string]interface{}{"appId": appID, "operation": "exec", "sql": "INSERT INTO item VALUES (?, ?, ?, ?)", "params": []interface{}{"a", 1.5, true, nil}}, true},
		{"schema", Database, map[string]interface{}{"appId": appID, "operation": "schema"}, true},
		{"database by path", Database, map[string]interface{}{"appId": "apps/tracker", "operation": "schema"}, false},
		{"unknown operation", Database, map[string]interface{}{"appId": appID, "operation": "drop"}, false},
		{"object param", Database, map[string]interface{}{"appId": appID, "operation": "query", "sql": "SELECT ?", "params": []interface{}{map[string]interface{}{"a": 1}}}, false},
		{"too much sql", Database, map[string]interface{}{"appId": appID, "operation": "exec", "sql": strings.Repeat("a", MaximumDatabaseSQLBytes+1)}, false},
		{"database of another person", Database, map[string]interface{}{"appId": appID, "operation": "schema", "owner": "someone"}, false},
		{"image", GenerateImage, map[string]interface{}{"prompt": "a seal", "path": "images/seal.png"}, true},
		{"image with a style", GenerateImage, map[string]interface{}{"prompt": "a seal", "style": "cartoon"}, true},
		{"image from pictures", GenerateImage, map[string]interface{}{"prompt": "an app icon in this likeness", "images": []interface{}{"uploads/logo.png", "images/seal.webp"}}, true},
		{"image with no pictures", GenerateImage, map[string]interface{}{"prompt": "a seal", "images": []interface{}{}}, false},
		{"image with too many pictures", GenerateImage, map[string]interface{}{"prompt": "a seal", "images": []interface{}{"a.png", "b.png", "c.png", "d.png", "e.png"}}, false},
		{"image with a repeated picture", GenerateImage, map[string]interface{}{"prompt": "a seal", "images": []interface{}{"a.png", "a.png"}}, false},
		{"image with an empty picture path", GenerateImage, map[string]interface{}{"prompt": "a seal", "images": []interface{}{""}}, false},
		{"video", GenerateVideo, map[string]interface{}{"prompt": "a seal surfing", "seconds": 6, "aspectRatio": "9:16", "image": "images/seal.png", "path": "media/seal.mp4"}, true},
		{"video too long", GenerateVideo, map[string]interface{}{"prompt": "a seal", "seconds": MaximumVideoSeconds + 1}, false},
		{"video with a model", GenerateVideo, map[string]interface{}{"prompt": "a seal", "model": "xai/grok"}, false},
		{"image with an empty style", GenerateImage, map[string]interface{}{"prompt": "a seal", "style": ""}, false},
		{"image with a long style", GenerateImage, map[string]interface{}{"prompt": "a seal", "style": strings.Repeat("é", MaximumImageStyleRunes+1)}, false},
		{"set style", SetImageStyle, map[string]interface{}{"style": strings.Repeat("é", MaximumImageStyleRunes)}, true},
		{"clear style", SetImageStyle, map[string]interface{}{"style": ""}, true},
		{"set style without a style", SetImageStyle, map[string]interface{}{}, false},
		{"set style for someone else", SetImageStyle, map[string]interface{}{"style": "cartoon", "userId": "23"}, false},
		{"find a place", FindPlace, map[string]interface{}{"query": "Lalbagh Botanical Garden"}, true},
		{"find places near one", FindPlace, map[string]interface{}{"query": "cafes", "near": "place:a84f20c6e917", "limit": 5}, true},
		{"find a place without a query", FindPlace, map[string]interface{}{"limit": 3}, false},
		{"find a place with an empty query", FindPlace, map[string]interface{}{"query": ""}, false},
		{"find a place with a long query", FindPlace, map[string]interface{}{"query": strings.Repeat("a", MaximumPlaceQueryRunes+1)}, false},
		{"find places near free text", FindPlace, map[string]interface{}{"query": "cafes", "near": "Indiranagar"}, false},
		{"find too many places", FindPlace, map[string]interface{}{"query": "cafes", "limit": 6}, false},
		{"find a place at coordinates", FindPlace, map[string]interface{}{"query": "cafes", "lat": 12.9, "lon": 77.6}, false},
		{"route", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917", "place:4b2f9c0e1a77"}}, true},
		{"shortest round trip", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917", "place:4b2f9c0e1a77", "place:000000000001"}, "end": "place:a84f20c6e917", "optimize": true, "mode": "walk", "units": "mi"}, true},
		{"route to one stop", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917"}}, false},
		{"route through a stop twice", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917", "place:a84f20c6e917"}}, false},
		{"route through free text", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917", "95131 San Jose"}}, false},
		{"route by plane", Route, map[string]interface{}{"stops": []interface{}{"place:a84f20c6e917", "place:4b2f9c0e1a77"}, "mode": "fly"}, false},
		{"route through too many stops", Route, map[string]interface{}{"stops": func() []interface{} {
			stops := []interface{}{}
			for i := 0; i <= MaximumRouteStops; i++ {
				stops = append(stops, fmt.Sprintf("place:%012x", i))
			}
			return stops
		}()}, false},
	}
	for _, tc := range cases {
		err := catalog.ValidateDefinitionInput(t.Context(), definition.ID, definition.Version, skill.DefinitionSourceIdentity(definition), tc.action, tc.input)
		if tc.valid && err != nil || !tc.valid && err == nil {
			t.Fatalf("%s: schema validation: %v", tc.name, err)
		}
	}
}

// Files are shown by linking them in the answer; there is no present tool.
func TestBuiltinHasNoPresentTool(t *testing.T) {
	definition := SkillDefinition()
	if _, ok := definition.Actions["present"]; ok {
		t.Fatal("the built-in Skill still has present")
	}
	for _, name := range definition.Prompt.AllowedTools {
		if name == "present" {
			t.Fatal("present is still an allowed tool")
		}
	}
	if strings.Contains(definition.Prompt.Instructions, "present") {
		t.Fatalf("the built-in prompt still mentions present")
	}
}

func TestDatabaseResultsFitItsOutputContract(t *testing.T) {
	catalog, definition := builtinContractCatalog(t)
	bound := &skill.BoundAction{Definition: definition, Binding: &skill.Binding{}, Action: definition.Actions[Database]}
	rows := make([]interface{}, MaximumDatabaseRows)
	for i := range rows {
		rows[i] = []interface{}{i, "title", nil}
	}
	for _, output := range []map[string]interface{}{
		{"operation": "query", "columns": []interface{}{"id", "title", "note"}, "rows": rows, "truncated": true},
		{"operation": "exec", "changes": 2},
		{"operation": "schema", "tables": []interface{}{map[string]interface{}{"name": "item", "columns": []interface{}{
			map[string]interface{}{"name": "id", "type": "INTEGER", "notNull": false, "primaryKey": true}}}}},
	} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err != nil {
			t.Fatalf("valid database result rejected: %v", err)
		}
	}
	for _, output := range []map[string]interface{}{
		{"operation": "query", "rows": append(rows, []interface{}{1})},
		{"operation": "exec", "changes": -1},
		{"changes": 1},
	} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err == nil {
			t.Fatalf("invalid database result accepted: %#v", output)
		}
	}
}
