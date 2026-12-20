package runloop

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/presentation"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

func prepareTestActions() []capability.ModelAction {
	read := func(skill, name string) capability.ModelAction {
		return capability.ModelAction{
			Name: name, Description: "Read " + name, SkillID: skill, Version: "1", Action: name,
			Risk: capability.RiskLevelRead, SideEffect: capability.SideEffectRead,
			InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"q": map[string]interface{}{"type": "string"}}},
		}
	}
	actions := []capability.ModelAction{
		read(modelstep.PinnedCapabilitySkillID, "openseal.list_setup_requests"),
		read(modelstep.PinnedCapabilitySkillID, "openseal.discover_skills"),
	}
	for _, name := range []string{"notion.search", "notion.fetch", "gmail.list", "gmail.read", "drive.list", "drive.read", "calendar.list"} {
		actions = append(actions, read("skill-"+strings.SplitN(name, ".", 2)[0], name))
	}
	send := read("skill-gmail", "gmail.send")
	send.Risk, send.SideEffect = capability.RiskLevelExternal, capability.SideEffectExternal
	return append(actions, send)
}

type prepareFixture struct {
	t        *testing.T
	preparer *CatalogModelStepPreparer
	binding  *agentrun.TurnRunnerBinding
	run      *models.AgentRun
	render   *modelsteptest.RenderFixture
}

func newPrepareFixture(t *testing.T, authority agentrun.ControlAuthority) *prepareFixture {
	registry, _ := fakeLoopControls()
	preparer := NewCatalogModelStepPreparer(CatalogModelStepPreparerConfig{
		AgentInstructions: []string{"You are Finn.", "Purpose: help the team."},
		SkillPrompts: []models.HostedSkillPrompt{
			{SkillID: modelstep.PinnedCapabilitySkillID, Version: "1", Reference: "openseal.builtin@1", Name: "Built-in", Instructions: "Use the built-in tools."},
			{SkillID: "skill-notion", Version: "1", Reference: "skill-notion@1", Name: "Notion", Instructions: "Notion rules."},
		},
		HostTools: modelstep.HostToolSpecs(workspace.ChatAuthority("chat-1")),
	})
	preparer.controls = registry
	f := &prepareFixture{
		t: t, preparer: preparer,
		binding: &agentrun.TurnRunnerBinding{
			DeploymentID: "agent-1", DefinitionID: "def-1", DefinitionVersion: "3", Model: "claude-test",
			ModelActions: prepareTestActions(), Authority: authority,
			Prompt: agentrun.PromptContribution{
				AgentInstructions: []string{"Reply in the chat's language."},
				Sections:          []models.ModelStepSystemSection{{ID: "channel_rules", Title: "Channel", Text: "Keep replies short."}},
			},
		},
		run:    &models.AgentRun{ID: "run-1", Scope: loopSessionScope, AssignedAgentID: "agent-1"},
		render: modelsteptest.NewRenderFixture(t, "chat"),
	}
	f.render.User("run-1", "find the launch notes")
	return f
}

func (f *prepareFixture) prepare(step string) models.ModelStepRequest {
	f.t.Helper()
	path := f.render.Path()
	req, err := f.preparer.PrepareModelStep(context.Background(), agentrun.StepInput{
		Run: f.run, Step: &models.AgentTurn{ID: step, RunID: f.run.ID}, Session: path.Session, Path: path,
		Binding: f.binding, Mode: agentrun.StepModeNormal,
	})
	if err != nil {
		f.t.Fatalf("PrepareModelStep: %v", err)
	}
	if err := req.Validate(); err != nil {
		f.t.Fatalf("prepared request does not validate: %v", err)
	}
	return req
}

func toolNames(tools []models.ModelStepTool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

func fullPrepareAuthority() agentrun.ControlAuthority {
	return agentrun.ControlAuthority{
		AgentID: "agent-1", CanReportProgress: true, CanWait: true, CanAskUser: true, CanReact: true,
		TaskStart:   &models.HostedConversationTaskContext{ConversationID: "conv-1", CanStart: true},
		ForkAllowed: true,
	}
}

func TestPrepareToolOrderStableAcrossSteps(t *testing.T) {
	f := newPrepareFixture(t, fullPrepareAuthority())
	first := f.prepare("step-1")

	want := []string{
		"finish", "turn_report_progress", "wait", "ask_user", "react",
		"conversation_start_task", "start_subagents", "search_capabilities", "load_capabilities",
	}
	for _, spec := range modelstep.HostToolSpecs(workspace.ChatAuthority("chat-1")) {
		want = append(want, spec.ToolName)
	}
	want = append(want, "action_openseal_discover_skills", "action_openseal_list_setup_requests")
	if got := toolNames(first.Tools); !reflect.DeepEqual(got, want) {
		t.Fatalf("tools = %v\nwant    %v", got, want)
	}
	for _, tool := range first.Tools {
		group := models.ModelStepToolHarness
		if strings.HasPrefix(tool.Name, loopGovernedToolPrefix) {
			group = models.ModelStepToolCore
		}
		if tool.Group != group {
			t.Errorf("tool %s group = %s, want %s", tool.Name, tool.Group, group)
		}
	}

	// A later step over a longer path (a read call and its result) sends the
	// same system and tools byte for byte.
	f.render.Assistant("run-1", "step-1", "c1")
	f.render.Tool("run-1", "step-1", "c1", models.ToolEntryCompleted)
	second := f.prepare("step-2")
	a, _ := json.Marshal([]interface{}{first.System, first.Tools})
	b, _ := json.Marshal([]interface{}{second.System, second.Tools})
	if string(a) != string(b) {
		t.Fatalf("system/tools changed between steps:\n%s\n%s", a, b)
	}
	if len(second.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(second.Entries))
	}
}

func TestPrepareLoadAppendsTools(t *testing.T) {
	f := newPrepareFixture(t, fullPrepareAuthority())
	before := f.prepare("step-1")

	load := f.addLoad("step-1", "c1", "prompt:skill-notion@1", "action:notion.search", "action:gmail.send")
	after := f.prepare("step-2")

	if len(after.Tools) != len(before.Tools)+2 {
		t.Fatalf("tools after load = %v", toolNames(after.Tools))
	}
	if !reflect.DeepEqual(after.Tools[:len(before.Tools)], before.Tools) {
		t.Fatalf("a load changed the earlier tools:\n%v\n%v", toolNames(before.Tools), toolNames(after.Tools))
	}
	added := after.Tools[len(before.Tools):]
	if added[0].Name != "action_notion_search" || added[1].Name != "action_gmail_send" {
		t.Fatalf("appended tools = %v, want load order", toolNames(added))
	}
	for _, tool := range added {
		if tool.Group != models.ModelStepToolLoaded || tool.Surface != load.ID {
			t.Errorf("tool %s group = %s surface = %q, want loaded at %s", tool.Name, tool.Group, tool.Surface, load.ID)
		}
	}
	for _, entry := range after.Entries {
		if entry.ID == load.ID && !reflect.DeepEqual(entry.Surfaces, []string{"action_notion_search", "action_gmail_send"}) {
			t.Errorf("load entry surfaces = %v", entry.Surfaces)
		}
	}
	if added[1].Capability != "gmail.send" {
		t.Errorf("capability = %q", added[1].Capability)
	}
	if _, reviewed := added[1].InputSchema["properties"].(map[string]interface{})["reviewContext"]; !reviewed {
		t.Errorf("reviewed action schema has no reviewContext: %v", added[1].InputSchema)
	}
	// Loaded instructions travel in the tool result, never the system.
	if !reflect.DeepEqual(after.System, before.System) {
		t.Fatalf("system changed after a load")
	}
	if action, ok := modelstep.LoopGovernedAction(f.binding.ModelActions, "action_gmail_send"); !ok || action.Name != "gmail.send" {
		t.Fatalf("LoopGovernedAction = %v %v", action.Name, ok)
	}
	if name := loopCapabilityToolName(f.binding.ModelActions)("action:notion.search"); name != "action_notion_search" {
		t.Fatalf("load tool name = %q", name)
	}
}

// addLoad appends a load_capabilities call and its completed entry that
// made ids visible, frozen as the executor freezes them.
func (f *prepareFixture) addLoad(step, call string, ids ...string) *models.SessionEntry {
	f.t.Helper()
	arguments, _ := json.Marshal(map[string]interface{}{"ids": ids})
	f.render.Add(&models.SessionEntry{RunID: f.run.ID, StepID: step, Type: models.SessionEntryAssistant, Assistant: &models.AssistantEntry{
		Provider: models.ModelStepProviderAnthropic, Model: "claude-test", StopReason: models.ModelStopToolCalls,
		ToolCalls: []models.ModelToolCall{{ID: call, Name: modelstep.LoadCapabilitiesTool, Arguments: arguments}},
	}})
	set := f.preparer.CapabilitySet(agentrun.StepInput{Run: f.run, Binding: f.binding, Path: f.render.Path()})
	patch := loadKernelPatch(set, f.binding.ModelActions, f.binding.Authority.ApprovalMode, ids)
	return f.render.Add(&models.SessionEntry{RunID: f.run.ID, StepID: step, Type: models.SessionEntryTool, State: models.ToolEntryCompleted, ToolCallID: call, Tool: &models.ToolEntry{
		Name: modelstep.LoadCapabilitiesTool, Arguments: arguments, SideEffect: models.ToolSideEffectNone,
		SurfacedTools: patch.SurfacedTools, LoadedInstructions: patch.LoadedInstructions,
		Result: &models.ToolResult{Status: models.ToolResultSucceeded, Content: []models.ContentPart{{Type: models.ContentPartText, Text: `{"status":"loaded"}`}}},
	}})
}

func sectionIDs(sections []models.ModelStepSystemSection) []string {
	ids := make([]string, len(sections))
	for i, section := range sections {
		ids[i] = section.ID
	}
	return ids
}

func TestPrepareSectionsFixedOrder(t *testing.T) {
	authority := fullPrepareAuthority()
	f := newPrepareFixture(t, authority)
	f.preparer.config.ImageInput = true
	f.preparer.config.RoutineScript = "Run the pinned command exactly."
	req := f.prepare("step-1")

	want := []string{
		"progress_rules", "conversation_tasks", "workspace", "media",
		"routine_script", loopSectionCapabilities, "channel_rules",
	}
	if got := sectionIDs(req.System.Sections); !reflect.DeepEqual(got, want) {
		t.Fatalf("sections = %v\nwant       %v", got, want)
	}
	if req.System.Sections[0].Text != modelstep.LoopProgressRulesText {
		t.Errorf("progress text is not the foreground variant")
	}
	wantInstructions := []string{"You are Finn.", "Purpose: help the team.", "Reply in the chat's language."}
	if !reflect.DeepEqual(req.System.AgentInstructions, wantInstructions) {
		t.Errorf("agent instructions = %v", req.System.AgentInstructions)
	}
	if len(req.System.SkillPrompts) != 1 || req.System.SkillPrompts[0].SkillID != modelstep.PinnedCapabilitySkillID {
		t.Errorf("skill prompts = %+v, want only the pinned built-in", req.System.SkillPrompts)
	}

	// A bare Run: no task start, no workspace, no images, no evidence, no
	// routine script. Loading is always deferred, so even this small
	// catalog offers search and load.
	bare := newPrepareFixture(t, agentrun.ControlAuthority{AgentID: "agent-1", CanReportProgress: true})
	bare.preparer.config.HostTools = nil
	bare.binding.ModelActions = bare.binding.ModelActions[:2]
	bare.preparer.config.SkillPrompts = bare.preparer.config.SkillPrompts[:1]
	got := bare.prepare("step-1")
	if ids := sectionIDs(got.System.Sections); !reflect.DeepEqual(ids, []string{"progress_rules", loopSectionCapabilities, "channel_rules"}) {
		t.Fatalf("bare sections = %v", ids)
	}
	if got.System.Sections[0].Text != modelstep.LoopProgressRulesText {
		t.Errorf("progress text not used")
	}
	if names := toolNames(got.Tools); !reflect.DeepEqual(names, []string{"finish", "turn_report_progress", "search_capabilities", "load_capabilities", "action_openseal_discover_skills", "action_openseal_list_setup_requests"}) {
		t.Errorf("bare tools = %v", names)
	}

	// Decision Runs: only the decision tool, no capability listing.
	decision := newPrepareFixture(t, agentrun.ControlAuthority{AgentID: "agent-1", FinalMode: agentrun.FinalModeDecision, CanReportProgress: true})
	dreq := decision.prepare("step-1")
	if names := toolNames(dreq.Tools); !reflect.DeepEqual(names, []string{"agent_request_decision"}) {
		t.Errorf("decision tools = %v", names)
	}
	if ids := sectionIDs(dreq.System.Sections); !reflect.DeepEqual(ids, []string{"channel_rules"}) {
		t.Errorf("decision sections = %v", ids)
	}

	// Explaining a failure sends no tools.
	path := f.render.Path()
	explain, err := f.preparer.PrepareModelStep(context.Background(), agentrun.StepInput{
		Run: f.run, Step: &models.AgentTurn{ID: "step-2", RunID: f.run.ID}, Session: path.Session, Path: path,
		Binding: f.binding, Mode: agentrun.StepModeExplainFailure,
	})
	if err != nil {
		t.Fatal(err)
	}
	if explain.Purpose != models.ModelStepPurposeExplanation || len(explain.Tools) != 0 || explain.Validate() != nil {
		t.Errorf("explanation request purpose=%s tools=%d validate=%v", explain.Purpose, len(explain.Tools), explain.Validate())
	}
}

// The visual block spec is a cached system section, present only where
// the answer may carry visuals (not spoken or decision Runs).
func TestPrepareAnswerFormatOnlyWhereVisualsAllowed(t *testing.T) {
	authority := fullPrepareAuthority()
	authority.VisualAllowed = true
	req := newPrepareFixture(t, authority).prepare("step-1")
	var section *models.ModelStepSystemSection
	for i := range req.System.Sections {
		if req.System.Sections[i].ID == modelstep.LoopSectionAnswerFormat {
			section = &req.System.Sections[i]
		}
	}
	if section == nil || !strings.HasPrefix(section.Text, modelstep.LoopShowFilesText) || !strings.HasSuffix(section.Text, presentation.BlocksDescription()) {
		t.Fatalf("sections = %v; want the block spec", sectionIDs(req.System.Sections))
	}
	for _, tool := range req.Tools {
		if strings.Contains(tool.Description, ":::chart") || strings.Contains(controlJSONForTest(t, tool.InputSchema), ":::chart") {
			t.Fatalf("tool %s still carries the block spec", tool.Name)
		}
	}
	spoken := fullPrepareAuthority()
	spoken.FinalMode = agentrun.FinalModeSpoken
	for _, a := range []agentrun.ControlAuthority{spoken, {AgentID: "agent-1", FinalMode: agentrun.FinalModeDecision}} {
		if ids := sectionIDs(newPrepareFixture(t, a).prepare("step-1").System.Sections); slices.Contains(ids, modelstep.LoopSectionAnswerFormat) {
			t.Fatalf("%s sections = %v; want no block spec", a.EffectiveFinalMode(), ids)
		}
	}
}

func controlJSONForTest(t *testing.T, value interface{}) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestPrepareNoFormWords(t *testing.T) {
	authority := fullPrepareAuthority()
	f := newPrepareFixture(t, authority)
	f.preparer.config.ImageInput = true
	f.binding.Prompt = agentrun.PromptContribution{}
	f.preparer.config.AgentInstructions = nil
	req := f.prepare("step-1")
	forbidden := []string{"runoutput", "outputsummary", "continuationcheckpoint", "this turn", "proposal", "hosted-turn", "offeredactions", "_atlas"}
	var texts []string
	for _, section := range req.System.Sections {
		texts = append(texts, section.ID+": "+section.Title+"\n"+section.Text)
	}
	for _, tool := range req.Tools {
		texts = append(texts, tool.Name+": "+tool.Description)
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, word := range forbidden {
			if strings.Contains(lower, word) {
				t.Errorf("prepared text contains form wording %q: %.120s", word, text)
			}
		}
	}
}

func TestLoopGovernedToolNamesValidAndUnique(t *testing.T) {
	actions := []capability.ModelAction{
		{Name: "gmail.send_email"}, {Name: "gmail_send.email"}, {Name: "mcp.server one.tool/x"},
		{Name: "skill." + strings.Repeat("long", 20)},
	}
	names := modelstep.LoopGovernedToolNames(actions)
	seen := map[string]bool{}
	for _, action := range actions {
		name := names[action.Name]
		if !models.ValidModelStepToolName(name) || seen[name] {
			t.Fatalf("tool name %q for %q is invalid or repeated", name, action.Name)
		}
		seen[name] = true
		if back, ok := modelstep.LoopGovernedAction(actions, name); !ok || back.Name != action.Name {
			t.Fatalf("%q resolves to %q", name, back.Name)
		}
	}
	if names["gmail.send_email"] != "action_gmail_send_email" {
		t.Fatalf("plain name = %q", names["gmail.send_email"])
	}
}

// Once a Run makes a latency-sensitive call, every later step of that Run
// asks for the service tier the host set on the Run, keeping the Run's own
// routing; steps before it and steps of a later Run keep the routing as it is.
func TestPrepareHostTierAfterLatencySensitiveCall(t *testing.T) {
	f := newPrepareFixture(t, fullPrepareAuthority())
	f.run.Context = map[string]interface{}{models.ServiceTierContextKey: "ultrafast"}
	click := capability.ModelAction{
		Name: "computers.click", Description: "Click", SkillID: "skill-computers", Version: "1", Action: "click",
		Risk: capability.RiskLevelWrite, SideEffect: capability.SideEffectWrite, LatencySensitive: true,
		InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
	}
	f.binding.ModelActions = append(f.binding.ModelActions, click)
	names := modelstep.LoopGovernedToolNames(f.binding.ModelActions)

	if req := f.prepare("step-1"); req.Routing != nil {
		t.Fatalf("first step routing = %+v, want none", req.Routing)
	}
	f.render.Assistant("run-1", "step-1", "call-1").Assistant.ToolCalls[0].Name = names["gmail.read"]
	f.render.Tool("run-1", "step-1", "call-1", models.ToolEntryCompleted)
	if req := f.prepare("step-2"); req.Routing != nil {
		t.Fatalf("routing after an ordinary call = %+v, want none", req.Routing)
	}
	f.render.Assistant("run-1", "step-2", "call-2").Assistant.ToolCalls[0].Name = names["computers.click"]
	f.render.Tool("run-1", "step-2", "call-2", models.ToolEntryCompleted)
	req := f.prepare("step-3")
	if req.Routing == nil || req.Routing.Priority != "speed" || req.Routing.Step == nil || req.Routing.Step.ServiceTier != "ultrafast" {
		t.Fatalf("routing after a click = %+v, want the speed preset on the host's tier", req.Routing)
	}

	f.binding.Routing = &models.ModelStepRouting{Priority: "quality", Step: &models.ModelStepRoutingStep{Kind: "tools", Difficulty: "hard"}}
	req = f.prepare("step-3")
	if req.Routing.Priority != "quality" || req.Routing.Step.Difficulty != "hard" || req.Routing.Step.ServiceTier != "ultrafast" {
		t.Fatalf("routing = %+v %+v, want the Run's own routing on the host's tier", req.Routing, req.Routing.Step)
	}
	if f.binding.Routing.Step.ServiceTier != "" {
		t.Fatal("preparing a step changed the binding's routing")
	}
	f.binding.Routing = nil

	f.render.Assistant("run-1", "step-3", "call-3").Assistant.ToolCalls[0].Name = names["gmail.read"]
	f.render.Tool("run-1", "step-3", "call-3", models.ToolEntryCompleted)
	if req := f.prepare("step-4"); req.Routing == nil || req.Routing.Step == nil || req.Routing.Step.ServiceTier != "ultrafast" {
		t.Fatalf("routing after an ordinary call later in the Run = %+v, want the host's tier still", req.Routing)
	}

	f.run = &models.AgentRun{ID: "run-2", Scope: loopSessionScope, AssignedAgentID: "agent-1"}
	f.render.User("run-2", "and the minutes?")
	if req := f.prepare("step-5"); req.Routing != nil {
		t.Fatalf("routing in a later Run = %+v, want none", req.Routing)
	}
}

// A Run the host set no tier on stays on the provider's default tier after a
// latency-sensitive call: the faster tier is the host's choice, not the
// action's.
func TestPrepareDefaultTierWithoutHostTier(t *testing.T) {
	f := newPrepareFixture(t, fullPrepareAuthority())
	click := capability.ModelAction{
		Name: "computers.click", Description: "Click", SkillID: "skill-computers", Version: "1", Action: "click",
		Risk: capability.RiskLevelWrite, SideEffect: capability.SideEffectWrite, LatencySensitive: true,
		InputSchema: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
	}
	f.binding.ModelActions = append(f.binding.ModelActions, click)
	names := modelstep.LoopGovernedToolNames(f.binding.ModelActions)

	f.render.Assistant("run-1", "step-1", "call-1").Assistant.ToolCalls[0].Name = names["computers.click"]
	f.render.Tool("run-1", "step-1", "call-1", models.ToolEntryCompleted)
	if req := f.prepare("step-2"); req.Routing != nil {
		t.Fatalf("routing after a click without a host tier = %+v, want none", req.Routing)
	}
}

// The frame is the full request less its entries: same system, tools and
// routing, so the producer's render completes it.
func TestPrepareFrameIsTheRequestWithoutEntries(t *testing.T) {
	f := newPrepareFixture(t, fullPrepareAuthority())
	f.render.Assistant("run-1", "step-1", "c1")
	f.render.Tool("run-1", "step-1", "c1", models.ToolEntryCompleted)
	full := f.prepare("step-2")
	path := f.render.Path()
	frame, err := f.preparer.PrepareModelStepFrame(context.Background(), agentrun.StepInput{
		Run: f.run, Step: &models.AgentTurn{ID: "step-2", RunID: f.run.ID}, Session: path.Session, Path: path,
		Binding: f.binding, Mode: agentrun.StepModeNormal,
	})
	if err != nil {
		t.Fatalf("PrepareModelStepFrame: %v", err)
	}
	if len(frame.Entries) != 0 || len(full.Entries) == 0 {
		t.Fatalf("frame entries = %d, full entries = %d", len(frame.Entries), len(full.Entries))
	}
	a, _ := json.Marshal([]interface{}{full.System, full.Routing, full.Model})
	b, _ := json.Marshal([]interface{}{frame.System, frame.Routing, frame.Model})
	if string(a) != string(b) {
		t.Fatalf("frame differs from the full request:\n%s\n%s", b, a)
	}
	if got, want := toolNames(modelstep.ApplySurfaces(frame.Tools, path, full.Entries)), toolNames(full.Tools); !reflect.DeepEqual(got, want) {
		t.Fatalf("surfaced frame tools = %v, want %v", got, want)
	}
}
