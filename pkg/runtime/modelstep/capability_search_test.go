package modelstep_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/routine"
	"github.com/axiom-studio/openseal/pkg/skill"
)

var capabilitySearchFixtureTools = []string{
	"search_pages", "create_page", "update_page", "delete_page", "list_databases", "query_database", "create_database",
	"get_user", "list_users", "add_comment", "list_comments", "get_block", "append_block", "delete_block",
	"move_page", "duplicate_page", "export_page", "share_page", "archive_page", "restore_page",
}

// capabilitySearchFixture is an Agent with servers connected MCP servers of
// toolsPerServer binding tools each, named like the kernel names them.
func capabilitySearchFixture(servers, toolsPerServer int) modelstep.CapabilityCatalog {
	catalog := modelstep.CapabilityCatalog{Scope: models.Scope{Kind: "tenant", ID: "11"}, AgentID: "agent"}
	for server := 0; server < servers; server++ {
		slug := fmt.Sprintf("svc%04d", server)
		for tool := 0; tool < toolsPerServer; tool++ {
			name := capabilitySearchFixtureTools[tool%len(capabilitySearchFixtureTools)]
			verb, object, _ := strings.Cut(name, "_")
			catalog.Actions = append(catalog.Actions, capability.ModelAction{
				Name: "mcp." + slug + "." + name, Description: fmt.Sprintf("%s a %s in Service %d.", strings.ToUpper(verb[:1])+verb[1:], object, server),
				SkillID: "openseal.mcp", Version: "1.0.0", BindingID: slug, BindingRevision: 1, Action: "read",
				SideEffect: capability.SideEffectRead, Risk: capability.RiskLevelRead,
				InputSchema: map[string]interface{}{"type": "object"},
				BindingTool: &capability.ModelActionBindingTool{Name: name, InputArgument: "arguments"},
			})
		}
	}
	return catalog
}

func searchArgs(query string) map[string]interface{} {
	return map[string]interface{}{"query": query}
}

func TestSearchCapabilitiesRanksExactNameFirst(t *testing.T) {
	s := modelstep.NewCapabilitySet(capabilitySearchFixture(100, 20), nil, modelstep.CapabilitySetConfig{})
	if !s.Searching() {
		t.Fatal("expected search mode")
	}
	content, isError := modelstep.ExecuteSearchCapabilities(s, map[string]interface{}{"query": "svc0042 search pages"}, 0)
	fields := decodeCapabilityContent(t, content)
	results, _ := fields["results"].([]interface{})
	if isError || fields["status"] != "search_results" || len(results) != modelstep.CapabilitySearchDefaultLimit ||
		results[0].(map[string]interface{})["id"] != "action:mcp.svc0042.search_pages" {
		t.Fatalf("search = %s", content)
	}
	first := results[0].(map[string]interface{})
	if first["kind"] != "action" || first["loaded"] != false || !strings.Contains(first["description"].(string), "Service 42") {
		t.Fatalf("result = %v", first)
	}
	// Description match and explicit limit (JSON numbers decode as float64).
	content, _ = modelstep.ExecuteSearchCapabilities(s, map[string]interface{}{"query": "Service 99 export", "limit": float64(3)}, 0)
	results = decodeCapabilityContent(t, content)["results"].([]interface{})
	if len(results) != 3 || results[0].(map[string]interface{})["id"] != "action:mcp.svc0099.export_page" {
		t.Fatalf("description search = %s", content)
	}
	// Search never loads anything.
	if s.Loaded("action:mcp.svc0042.search_pages") {
		t.Fatal("search loaded a capability")
	}
	for _, args := range []map[string]interface{}{
		{}, {"query": ""}, {"query": "  "}, {"query": "x", "limit": float64(21)}, {"query": "x", "limit": float64(0)},
		{"query": "x", "limit": 1.5}, {"query": "x", "extra": 1}, {"query": strings.Repeat("q", 201)}, {"query": 7},
	} {
		content, isError := modelstep.ExecuteSearchCapabilities(s, args, 0)
		if !isError || decodeCapabilityContent(t, content)["status"] != "invalid_arguments" {
			t.Fatalf("invalid search %v accepted: %s", args, content)
		}
	}
}

func TestSearchCapabilitiesMarksLoaded(t *testing.T) {
	catalog := capabilitySearchFixture(100, 20)
	s := modelstep.NewCapabilitySet(catalog, []string{"action:mcp.svc0001.get_user"}, modelstep.CapabilitySetConfig{})
	content, _ := modelstep.ExecuteSearchCapabilities(s, map[string]interface{}{"query": "svc0001 get user", "limit": 2}, 0)
	results := decodeCapabilityContent(t, content)["results"].([]interface{})
	if len(results) != 2 || results[0].(map[string]interface{})["id"] != "action:mcp.svc0001.get_user" ||
		results[0].(map[string]interface{})["loaded"] != true || results[1].(map[string]interface{})["loaded"] != false {
		t.Fatalf("loaded flags = %s", content)
	}
	// Loading a result in the same step marks it for a later search.
	if _, isError, _ := modelstep.ExecuteLoadCapabilities(s, loadArgs("action:mcp.svc0001.list_users"), capabilityToolName); isError {
		t.Fatal("load after search failed")
	}
	content, _ = modelstep.ExecuteSearchCapabilities(s, map[string]interface{}{"query": "svc0001 list users", "limit": 1}, 1)
	if r := decodeCapabilityContent(t, content)["results"].([]interface{})[0].(map[string]interface{}); r["loaded"] != true {
		t.Fatalf("after load = %s", content)
	}
}

func TestSearchCapabilitiesLimitEightPerRun(t *testing.T) {
	s := modelstep.NewCapabilitySet(capabilitySearchFixture(100, 20), nil, modelstep.CapabilitySetConfig{})
	var path []*models.SessionEntry
	for i := 0; i < modelstep.MaxCapabilitySearchesPerRun; i++ {
		count := modelstep.CapabilitySearchesThisRun(path, "run-1")
		if count != i {
			t.Fatalf("count = %d, want %d", count, i)
		}
		content, isError := modelstep.ExecuteSearchCapabilities(s, searchArgs("page"), count)
		if isError || decodeCapabilityContent(t, content)["status"] != "search_results" {
			t.Fatalf("search %d = %s", i, content)
		}
		path = append(path, &models.SessionEntry{ID: fmt.Sprintf("s%d", i), RunID: "run-1", Type: models.SessionEntryTool, State: models.ToolEntryCompleted,
			Tool: &models.ToolEntry{Name: modelstep.SearchCapabilitiesTool}})
	}
	// Errored searches and other Runs' searches do not count.
	path = append(path,
		&models.SessionEntry{ID: "err", RunID: "run-1", Type: models.SessionEntryTool, State: models.ToolEntryError, Tool: &models.ToolEntry{Name: modelstep.SearchCapabilitiesTool}},
		&models.SessionEntry{ID: "other", RunID: "run-0", Type: models.SessionEntryTool, State: models.ToolEntryCompleted, Tool: &models.ToolEntry{Name: modelstep.SearchCapabilitiesTool}},
		capabilityLoadEntry("load", "run-1", models.ToolEntryCompleted, "action:mcp.svc0001.get_user"))
	count := modelstep.CapabilitySearchesThisRun(path, "run-1")
	if count != modelstep.MaxCapabilitySearchesPerRun {
		t.Fatalf("count = %d", count)
	}
	content, isError := modelstep.ExecuteSearchCapabilities(s, searchArgs("page"), count)
	fields := decodeCapabilityContent(t, content)
	if isError || fields["status"] != "search_limit_reached" || fields["results"] != nil ||
		!strings.Contains(fields["next"].(string), "load_capabilities") {
		t.Fatalf("past the limit = %s", content)
	}
	if fresh := modelstep.CapabilitySearchesThisRun(path, "run-2"); fresh != 0 {
		t.Fatalf("a new Run starts with %d searches", fresh)
	}
}

func TestSearchCapabilitiesNoMatch(t *testing.T) {
	s := modelstep.NewCapabilitySet(capabilitySearchFixture(100, 20), nil, modelstep.CapabilitySetConfig{})
	for _, query := range []string{"zzzz qqqq", "the and of"} {
		content, isError := modelstep.ExecuteSearchCapabilities(s, searchArgs(query), 0)
		fields := decodeCapabilityContent(t, content)
		results, ok := fields["results"].([]interface{})
		if isError || fields["status"] != "no_match" || !ok || len(results) != 0 {
			t.Fatalf("no match %q = %s", query, content)
		}
	}
	// A catalog that lists everything still offers search, so the tool
	// list does not change when the catalog crosses the budget.
	listed := modelstep.NewCapabilitySet(modelsteptest.CapabilityCatalogFixture(), nil, modelstep.CapabilitySetConfig{})
	if listed.Searching() {
		t.Fatal("fixture must list its catalog")
	}
	if content, isError := modelstep.ExecuteSearchCapabilities(listed, searchArgs("notion"), 0); isError {
		t.Fatalf("search of a listed catalog = %s", content)
	}
	// A small catalog is deferred and searchable too.
	small := modelstep.NewCapabilitySet(modelstep.CapabilityCatalog{Actions: modelsteptest.CapabilityCatalogFixture().Actions[:1]}, nil, modelstep.CapabilitySetConfig{})
	if content, isError := modelstep.ExecuteSearchCapabilities(small, searchArgs("notion"), 0); isError {
		t.Fatalf("search of a small catalog = %s", content)
	}
	if _, isError := modelstep.ExecuteSearchCapabilities(nil, searchArgs("notion"), 0); !isError {
		t.Fatal("nil set must refuse search")
	}
}

func TestSearchCapabilitiesAtCatalogScale(t *testing.T) {
	s := modelstep.NewCapabilitySet(capabilitySearchFixture(2000, 20), nil, modelstep.CapabilitySetConfig{})
	content, isError := modelstep.ExecuteSearchCapabilities(s, map[string]interface{}{"query": "svc1234 create page", "limit": 5}, 0)
	results := decodeCapabilityContent(t, content)["results"].([]interface{})
	if isError || len(results) != 5 || results[0].(map[string]interface{})["id"] != "action:mcp.svc1234.create_page" {
		t.Fatalf("results = %s", content)
	}
	for _, result := range results {
		if !strings.Contains(result.(map[string]interface{})["id"].(string), "svc1234") {
			t.Fatalf("ranked an unrelated server: %v", results)
		}
	}
	if len(content) > models.MaxToolResultContentBytes {
		t.Fatalf("content is %d bytes", len(content))
	}
}

// ungrantedSearchCatalog is an Agent whose Slack binding allows sending only,
// with request_setup from the Skill management Skill.
func ungrantedSearchCatalog(withRequestSetup bool) modelstep.CapabilityCatalog {
	catalog := modelstep.CapabilityCatalog{Scope: models.Scope{Kind: "tenant", ID: "11"}, AgentID: "agent"}
	action := func(skillID, name, description string) capability.ModelAction {
		return capability.ModelAction{Name: skillID + "." + name, Description: description, SkillID: skillID, Version: "1.0.0",
			BindingID: skillID, BindingRevision: 1, Action: name, InputSchema: map[string]interface{}{"type": "object"}}
	}
	catalog.Actions = append(catalog.Actions,
		action("skill-slack", "slack-send", "Send a Slack message."),
		action("skill-files", "read-file", "Read a file by its file id, such as an image."))
	if withRequestSetup {
		catalog.Actions = append(catalog.Actions, action(models.SkillManagementSkillID, "request_setup", "Ask the user to configure a Skill."))
	}
	catalog.UngrantedActions = []capability.UngrantedAction{
		{BindingID: "slack-binding", SkillID: "skill-slack", SkillVersion: "2.5.1", SourceIdentity: "registry/skill-slack", Action: "slack-read-file",
			Description: "Read a file by its file id, such as an image."},
		// Allowed through another binding: never listed as ungranted.
		{BindingID: "other", SkillID: "skill-slack", SkillVersion: "2.5.1", Action: "slack-send", Description: "Send a Slack message."},
	}
	return catalog
}

func TestSearchCapabilitiesListsUngrantedActionsForRequestSetup(t *testing.T) {
	s := modelstep.NewCapabilitySet(ungrantedSearchCatalog(true), nil, modelstep.CapabilitySetConfig{})
	content, isError := modelstep.ExecuteSearchCapabilities(s, searchArgs("Slack get download view file attachment image by file id"), 0)
	fields := decodeCapabilityContent(t, content)
	results, _ := fields["results"].([]interface{})
	var ungranted map[string]interface{}
	for _, raw := range results {
		result := raw.(map[string]interface{})
		if result["id"] == "skill-slack.slack-read-file" {
			ungranted = result
		}
		if result["id"] == "skill-slack.slack-send" {
			t.Fatalf("an allowed action was listed as ungranted: %s", content)
		}
	}
	if isError || ungranted == nil || ungranted["access"] != "needs_access" || ungranted["loaded"] != false || ungranted["kind"] != "action" {
		t.Fatalf("search = %s", content)
	}
	setup, _ := ungranted["requestSetup"].(map[string]interface{})
	if setup["kind"] != "configure" || setup["skillId"] != "skill-slack" || setup["skillVersion"] != "latest" ||
		setup["sourceIdentity"] != "registry/skill-slack" || setup["bindingId"] != "slack-binding" ||
		fmt.Sprint(setup["requiredActions"]) != "[slack-read-file]" {
		t.Fatalf("requestSetup = %v", setup)
	}
	if _, schema := ungranted["inputSchema"]; schema {
		t.Fatalf("ungranted result exposes a schema: %v", ungranted)
	}
	next, _ := fields["next"].(string)
	if !strings.Contains(next, "needs_access") || !strings.Contains(next, "action:openseal.skills.request_setup") {
		t.Fatalf("next = %q", next)
	}
	// Naming the service ranks its ungranted action first.
	if results[0].(map[string]interface{})["id"] != "skill-slack.slack-read-file" {
		t.Fatalf("ungranted Slack action does not rank first: %s", content)
	}
	// An allowed action that matches as well ranks above it.
	content, _ = modelstep.ExecuteSearchCapabilities(s, searchArgs("read file image"), 1)
	results, _ = decodeCapabilityContent(t, content)["results"].([]interface{})
	if len(results) < 2 || results[0].(map[string]interface{})["id"] != "action:skill-files.read-file" ||
		results[1].(map[string]interface{})["id"] != "skill-slack.slack-read-file" {
		t.Fatalf("allowed action does not rank first: %s", content)
	}
	var loaded []string
	// It is never loadable.
	content, isError, loaded = modelstep.ExecuteLoadCapabilities(s, loadArgs("skill-slack.slack-read-file"), capabilityToolName)
	if !isError || len(loaded) != 0 || decodeCapabilityContent(t, content)["status"] != "not_available" {
		t.Fatalf("ungranted action loaded: %s", content)
	}
	content, isError, _ = modelstep.ExecuteLoadCapabilities(s, loadArgs("action:skill-slack.slack-read-file"), capabilityToolName)
	if !isError {
		t.Fatalf("ungranted action loaded: %s", content)
	}
}

func TestSearchCapabilitiesOmitsUngrantedActionsWithoutRequestSetup(t *testing.T) {
	s := modelstep.NewCapabilitySet(ungrantedSearchCatalog(false), nil, modelstep.CapabilitySetConfig{})
	content, _ := modelstep.ExecuteSearchCapabilities(s, searchArgs("slack read file image"), 0)
	if strings.Contains(string(content), "needs_access") || strings.Contains(string(content), "slack-read-file") {
		t.Fatalf("ungranted action listed without request_setup: %s", content)
	}
}

// "Save … as a command" must find amend_behavior, which saves / commands,
// before routines; the search reads only the descriptions' first 180
// characters, where both tools describe themselves.
func TestSearchCapabilitiesFindsSavingACommand(t *testing.T) {
	catalog := capabilitySearchFixture(100, 20)
	for _, definition := range []*skill.Definition{models.AgentManagementSkill(), routine.RunbookManagementSkill()} {
		for name, action := range definition.Actions {
			catalog.Actions = append(catalog.Actions, capability.ModelAction{
				Name: definition.ID + "." + name, Description: action.Description, SkillID: definition.ID, Version: definition.Version,
				Action: name, SideEffect: capability.SideEffectWrite, Risk: capability.RiskLevelWrite, InputSchema: map[string]interface{}{"type": "object"},
			})
		}
	}
	s := modelstep.NewCapabilitySet(catalog, nil, modelstep.CapabilitySetConfig{})
	for _, query := range []string{"save message as command", "save command", "save my last message as a command", "command"} {
		content, _ := modelstep.ExecuteSearchCapabilities(s, searchArgs(query), 0)
		results, _ := decodeCapabilityContent(t, content)["results"].([]interface{})
		if len(results) == 0 || results[0].(map[string]interface{})["id"] != "action:openseal.agents.amend_behavior" {
			t.Fatalf("search %q = %s", query, content)
		}
	}
}
