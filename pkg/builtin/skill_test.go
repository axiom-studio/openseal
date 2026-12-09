package builtin

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/skill"
)

func TestBuiltinAttachmentReadIsReferenceOnly(t *testing.T) {
	d := SkillDefinition()
	a := d.Actions[ReadAttachment]
	if d.ID != SkillID || string(a.Risk) != "read" || string(a.SideEffect) != "read" {
		t.Fatal("built-in attachment action must grant read-only access")
	}
	props := a.InputSchema["properties"].(map[string]interface{})
	if len(props) != 2 || props["artifactId"] == nil || props["version"] == nil || a.InputSchema["additionalProperties"] != false {
		t.Fatal("attachment input must contain only an exact artifact version, never paths or URLs")
	}
	if !d.Requirements.AlwaysAvailable || len(d.Prompt.AllowedTools) != len(d.Actions) {
		t.Fatal("every built-in tool must be in the prompt")
	}
}

func TestBuiltinMakingActionsStayBounded(t *testing.T) {
	d := SkillDefinition()
	for _, name := range []string{GenerateImage, GenerateVideo, SaveSite, PublishSite, SaveApp, OpenApp, Database} {
		a, ok := d.Actions[name]
		if !ok || a.InputSchema["additionalProperties"] != false || a.Retry.MaxAttempts != 1 || string(a.Idempotency) != "required" {
			t.Fatalf("%s must have a closed input and no automatic retry", name)
		}
	}
	if string(d.Actions[PublishSite].SideEffect) != "external" || string(d.Actions[GenerateImage].SideEffect) != "write" || string(d.Actions[SaveApp].SideEffect) != "write" {
		t.Fatal("publication and image generation must retain distinct side effects")
	}
}

func TestProfileImageActionIsBoundedSelfOnlyWrite(t *testing.T) {
	a := SkillDefinition().Actions[GenerateProfileImage]
	properties := a.InputSchema["properties"].(map[string]interface{})
	if len(properties) != 1 || properties["prompt"] == nil || a.InputSchema["additionalProperties"] != false || string(a.Risk) != "write" || string(a.SideEffect) != "write" || a.Retry.MaxAttempts != 1 {
		t.Fatal("profile action must not accept target, credentials, URLs or automatic retries")
	}
}

func TestAppDatabaseAndPictureStyleActions(t *testing.T) {
	d := SkillDefinition()
	if d.Version != "3.3.0" {
		t.Fatalf("version = %s", d.Version)
	}
	for _, gone := range []string{"save_app_data", "read_app_data"} {
		if _, ok := d.Actions[gone]; ok || strings.Contains(d.Prompt.Instructions, gone) {
			t.Fatalf("%s is still in the built-in Skill", gone)
		}
	}
	database := d.Actions[Database]
	if !strings.Contains(database.Description, "at most 200 rows") || string(database.SideEffect) != "write" || !strings.Contains(d.Prompt.Instructions, "database") {
		t.Fatalf("database = %#v", database)
	}
	style := d.Actions[SetImageStyle]
	if !strings.HasPrefix(style.Description, "Remember the picture style this user asked for") || style.InputSchema["additionalProperties"] != false || style.Retry.MaxAttempts != 1 {
		t.Fatalf("set_image_style = %#v", style)
	}
	if properties := style.InputSchema["properties"].(map[string]interface{}); len(properties) != 1 || properties["style"] == nil {
		t.Fatal("set_image_style must take only the style; the host decides whose it is")
	}
	if image := d.Actions[GenerateImage].InputSchema["properties"].(map[string]interface{})["style"].(map[string]interface{}); image["maxLength"] != MaximumImageStyleRunes {
		t.Fatalf("generate_image style = %#v", image)
	}
	if !strings.Contains(d.Prompt.Instructions, "pass them as images instead of describing them") {
		t.Fatal("the prompt must say to pass pictures to generate_image to edit them or follow their likeness")
	}
}

func TestFindPlaceIsReadOnlyAndReturnsPlaceIDs(t *testing.T) {
	catalog, d := builtinContractCatalog(t)
	a := d.Actions[FindPlace]
	if a.Description != "Look up real places (venues, landmarks, streets, towns) to show on a map or a place card. Refer to a result by its place id; never type coordinates." ||
		string(a.Risk) != "read" || string(a.SideEffect) != "read" || a.InputSchema["additionalProperties"] != false || a.Retry.MaxAttempts != 1 {
		t.Fatalf("find_place = %#v", a)
	}
	if properties := a.InputSchema["properties"].(map[string]interface{}); len(properties) != 3 {
		t.Fatalf("find_place input = %v", properties)
	}
	bound := &skill.BoundAction{Definition: d, Binding: &skill.Binding{}, Action: a}
	found := map[string]interface{}{"places": []interface{}{map[string]interface{}{
		"place": "place:4b2f9c0e1a77", "name": "Lalbagh Botanical Garden", "category": "garden", "address": "Mavalli, Bengaluru, Karnataka, India", "lat": 12.9507, "lon": 77.5848,
	}}}
	for _, output := range []map[string]interface{}{found, {"places": []interface{}{}}} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err != nil {
			t.Fatalf("valid find_place result rejected: %v", err)
		}
	}
	for _, output := range []map[string]interface{}{
		{"places": []interface{}{map[string]interface{}{"place": "123", "name": "x", "lat": 1, "lon": 1}}},
		{"places": []interface{}{map[string]interface{}{"place": "place:000000000001", "name": "x", "lat": 91, "lon": 1}}},
		{"places": []interface{}{map[string]interface{}{"place": "place:000000000001", "name": "x"}}},
	} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err == nil {
			t.Fatalf("invalid find_place result accepted: %v", output)
		}
	}
}

func TestRouteIsReadOnlyAndReturnsBoundedLegs(t *testing.T) {
	catalog, d := builtinContractCatalog(t)
	a := d.Actions[Route]
	if string(a.Risk) != "read" || string(a.SideEffect) != "read" || a.InputSchema["additionalProperties"] != false || a.Retry.MaxAttempts != 1 {
		t.Fatalf("route = %#v", a)
	}
	if !strings.Contains(d.Prompt.Instructions, "call route with their place ids") || !strings.Contains(d.Prompt.Instructions, "pass its id as near") {
		t.Fatal("the prompt must say when to call route and how to search near a place")
	}
	bound := &skill.BoundAction{Definition: d, Binding: &skill.Binding{}, Action: a}
	leg := map[string]interface{}{"from": "place:a84f20c6e917", "to": "place:4b2f9c0e1a77", "distance": 4.2, "minutes": 9, "steps": []interface{}{"Turn left onto Main Street (1.2 km)"}}
	stops := []interface{}{map[string]interface{}{"place": "place:a84f20c6e917", "name": "95131"}, map[string]interface{}{"place": "place:4b2f9c0e1a77", "name": "Dosa Point"}}
	routed := map[string]interface{}{"mode": "drive", "units": "km", "stops": stops, "legs": []interface{}{leg}, "distance": 4.2, "minutes": 9}
	if err := catalog.ValidateOutput(t.Context(), bound, routed); err != nil {
		t.Fatalf("valid route rejected: %v", err)
	}
	tooManySteps := make([]interface{}, MaximumRouteSteps+1)
	for i := range tooManySteps {
		tooManySteps[i] = "Continue"
	}
	for _, output := range []map[string]interface{}{
		{"mode": "drive", "units": "km", "stops": stops, "legs": []interface{}{}, "distance": 0, "minutes": 0},
		{"mode": "drive", "units": "km", "stops": stops, "legs": []interface{}{map[string]interface{}{"from": "place:a84f20c6e917", "to": "place:4b2f9c0e1a77", "distance": 1, "minutes": 1, "steps": tooManySteps}}, "distance": 1, "minutes": 1},
		{"mode": "drive", "units": "km", "stops": stops, "legs": []interface{}{leg}, "distance": 4.2, "minutes": 9, "geometry": []interface{}{}},
	} {
		if err := catalog.ValidateOutput(t.Context(), bound, output); err == nil {
			t.Fatalf("invalid route accepted: %v", output)
		}
	}
}

func TestBuiltinConfigHoldsTheGeoapifyKeyForTheHost(t *testing.T) {
	_, d := builtinContractCatalog(t)
	if d.Name != "Built-in tools" {
		t.Fatalf("name = %q", d.Name)
	}
	config := d.Config
	if config == nil || len(config.Scopes) != 1 || config.Scopes[0] != capability.SkillConfigScopeGlobal || len(config.Fields) != 1 || len(config.Setup) != 1 {
		t.Fatalf("config = %#v", config)
	}
	field := config.Fields[0]
	if field.Key != GeoapifyAPIKey || field.Label != "Geoapify API key" || field.Type != capability.SkillConfigFieldSecret ||
		field.EffectiveAudience() != capability.SkillConfigAudienceHost || !field.Summary || field.Required {
		t.Fatalf("field = %#v", field)
	}
	if links := config.Setup[0].Links; len(links) != 1 || links[0].URL != "https://myprojects.geoapify.com/" {
		t.Fatalf("setup = %#v", config.Setup)
	}
	for _, text := range []string{d.Name, d.Description, field.Label, field.Description, config.Setup[0].Title, config.Setup[0].Description, config.Setup[0].Links[0].Label} {
		for _, word := range []string{"openseal", "surface", "presentation", "artifact", "publish", "runbook", "objective"} {
			if strings.Contains(strings.ToLower(text), word) {
				t.Fatalf("operator text %q says %q", text, word)
			}
		}
	}
}

func TestPromptSendsHeavyWorkToTheSecureVM(t *testing.T) {
	for _, want := range []string{
		"Heavy work: do it in the secure VM with run_command",
		"git clone --filter=blob:none https://git.seal/github.com/<owner>/<repo>.git",
		"seal call <tool>",
		"Reading one or two files directly is fine.",
		"never tell the user you can't or offer text to paste instead",
	} {
		if !strings.Contains(Prompt, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
}

func TestCallSessionActionsOnlyRead(t *testing.T) {
	d := SkillDefinition()
	for _, name := range []string{ListCallSessions, ReadCallTranscript, SearchChats} {
		action, ok := d.Actions[name]
		if !ok || string(action.Risk) != "read" || string(action.SideEffect) != "read" || action.InputSchema["additionalProperties"] != false {
			t.Fatalf("%s = %+v", name, action)
		}
	}
	if !strings.Contains(d.Prompt.Instructions, ListCallSessions) || !strings.Contains(d.Prompt.Instructions, ReadCallTranscript) || !strings.Contains(d.Prompt.Instructions, SearchChats) {
		t.Fatal("the prompt does not say when to read calls")
	}
}

// Sites and apps have their own tools; the database and its id input work on
// either.
func TestSiteAndAppToolsSplit(t *testing.T) {
	d := SkillDefinition()
	property := func(schema map[string]interface{}, name string) map[string]interface{} {
		return schema["properties"].(map[string]interface{})[name].(map[string]interface{})
	}
	if got := property(d.Actions[Database].InputSchema, "appId")["pattern"]; got != `^(app|site)-[a-f0-9]{64}$` {
		t.Fatalf("database appId pattern %v", got)
	}
	if got := property(d.Actions[SaveApp].OutputSchema, "appId")["pattern"]; got != AppIDPattern {
		t.Fatalf("save_app appId pattern %v", got)
	}
	if got := property(d.Actions[SaveSite].OutputSchema, "siteId")["pattern"]; got != SiteIDPattern {
		t.Fatalf("save_site siteId pattern %v", got)
	}
	if got := property(d.Actions[PublishSite].InputSchema, "siteId")["pattern"]; got != SiteIDPattern {
		t.Fatalf("publish_site siteId pattern %v", got)
	}
	if got := property(d.Actions[OpenApp].InputSchema, "appId")["pattern"]; got != AppIDPattern {
		t.Fatalf("open_app appId pattern %v", got)
	}
	for action, want := range map[string]string{SaveSite: SiteArtifactType, PublishSite: PublicSiteArtifactType, SaveApp: AppArtifactType} {
		if got := d.Actions[action].EmittedArtifactTypes; len(got) != 1 || got[0] != want {
			t.Fatalf("%s emits %v", action, got)
		}
	}
	for _, gone := range []string{"publish_app"} {
		if _, ok := d.Actions[gone]; ok || strings.Contains(d.Prompt.Instructions, gone) {
			t.Fatalf("%s is still in the built-in Skill", gone)
		}
	}
	for _, want := range []string{"sites/garden/", "save_site", "publish_site", "apps/tracker/", "save_app", "open_app", "never published"} {
		if !strings.Contains(d.Prompt.Instructions, want) {
			t.Fatalf("the prompt does not mention %q", want)
		}
	}
}
