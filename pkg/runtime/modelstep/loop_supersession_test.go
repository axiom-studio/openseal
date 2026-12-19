package modelstep

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
)

// supersessionPath builds a single-session path. Each step is an assistant
// with one tool call and its tool entry.
type supersessionPath struct {
	t       *testing.T
	entries []*models.SessionEntry
}

var snapshotSupersession = models.ToolSupersession{Group: "browser.snapshot@b1", Action: "snapshot", KeyFields: []string{"sessionId", "tab"}}

func (p *supersessionPath) add(entry *models.SessionEntry) *models.SessionEntry {
	entry.SessionID = "ses_1"
	entry.Sequence = int64(len(p.entries) + 1)
	entry.ID = fmt.Sprintf("ses_1-%d", entry.Sequence)
	if entry.Tokens == 0 {
		entry.Tokens = EstimateEntryTokens(entry)
	}
	p.entries = append(p.entries, entry)
	return entry
}

// call appends a step whose one tool call returned output (nil output = no
// result) with the given state and status.
func (p *supersessionPath) call(step string, supersession *models.ToolSupersession, state models.ToolEntryState, status models.ToolResultStatus, output map[string]interface{}) *models.SessionEntry {
	p.t.Helper()
	callID := "call-" + step
	p.add(&models.SessionEntry{StepID: step, Type: models.SessionEntryAssistant, Assistant: &models.AssistantEntry{
		Model: "m", ToolCalls: []models.ModelToolCall{{ID: callID, Name: "action_browser_snapshot", Arguments: json.RawMessage(`{}`)}},
	}})
	value, err := json.Marshal(map[string]interface{}{"evidenceRef": "ev-" + step, "output": output})
	if err != nil {
		p.t.Fatal(err)
	}
	tool := &models.ToolEntry{Name: "action_browser_snapshot", Arguments: json.RawMessage(`{}`), SideEffect: models.ToolSideEffectRead,
		Result: &models.ToolResult{Status: status, IsError: status != models.ToolResultSucceeded, Content: []models.ContentPart{
			{Type: models.ContentPartJSON, Value: value},
			{Type: models.ContentPartImage, MediaType: "image/png", ActionCallID: "ac-" + step},
		}}}
	if supersession != nil {
		copied := *supersession
		tool.Supersession = &copied
	}
	return p.add(&models.SessionEntry{StepID: step, Type: models.SessionEntryTool, State: state, ToolCallID: callID, Tool: tool})
}

func (p *supersessionPath) snapshot(step, session, tab string) *models.SessionEntry {
	return p.call(step, &snapshotSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded,
		map[string]interface{}{"sessionId": session, "tab": tab, "text": "a long page text of " + step})
}

func (p *supersessionPath) path() *models.AgentSessionPath {
	session := &models.AgentSession{ID: "ses_1", NextSequence: int64(len(p.entries) + 1)}
	path, err := models.BuildAgentSessionPath([]*models.AgentSession{session}, [][]*models.SessionEntry{p.entries}, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	return path
}

func renderSupersession(t *testing.T, path *models.AgentSessionPath) map[string]models.ToolEntryView {
	t.Helper()
	views, err := ProjectSessionPath(context.Background(), path, SessionRenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]models.ToolEntryView{}
	calls := map[string]bool{}
	for _, view := range views {
		if view.Assistant != nil {
			for _, call := range view.Assistant.ToolCalls {
				calls[call.ID] = true
			}
		}
		if view.Tool != nil {
			if !calls[view.Tool.CallID] {
				t.Fatalf("tool result %s renders without its call", view.Tool.CallID)
			}
			tools[view.ID] = *view.Tool
		}
	}
	return tools
}

func requireStub(t *testing.T, view models.ToolEntryView, by string) {
	t.Helper()
	want := supersededToolText("snapshot", by)
	if view.Result.IsError || len(view.Result.Content) != 1 || view.Result.Content[0].Text != want {
		t.Fatalf("view %s = %+v, want stub %q", view.CallID, view.Result, want)
	}
}

func requireVerbatim(t *testing.T, view models.ToolEntryView) {
	t.Helper()
	if len(view.Result.Content) == 0 || view.Result.Content[0].Type != models.ContentPartJSON {
		t.Fatalf("view %s = %+v, want the full result", view.CallID, view.Result)
	}
}

func TestSupersededResultsRenderAsStubs(t *testing.T) {
	p := &supersessionPath{t: t}
	first := p.snapshot("s1", "browser-1", "t1")
	otherTab := p.snapshot("s2", "browser-1", "t2")
	otherSession := p.snapshot("s3", "browser-2", "t1")
	second := p.snapshot("s4", "browser-1", "t1")
	third := p.snapshot("s5", "browser-1", "t1")

	tools := renderSupersession(t, p.path())
	// The first is replaced by the second and names it, so its stub stays the
	// same when the third arrives.
	requireStub(t, tools[first.ID], "call-s4")
	requireStub(t, tools[second.ID], "call-s5")
	requireVerbatim(t, tools[third.ID])
	requireVerbatim(t, tools[otherTab.ID])
	requireVerbatim(t, tools[otherSession.ID])
	if tools[first.ID].CallID != "call-s1" || tools[first.ID].Name != "action_browser_snapshot" || tools[first.ID].State != models.ToolEntryCompleted {
		t.Fatalf("stubbed view lost its call identity: %+v", tools[first.ID])
	}
	if p.entries[1].Tool.Result.Content[0].Type != models.ContentPartJSON {
		t.Fatal("rendering changed the stored result")
	}
}

func TestSupersessionNeedsSameGroupAndSucceededKeyedResults(t *testing.T) {
	otherAction := snapshotSupersession
	otherAction.Group = "browser.screenshot@b1"
	otherBinding := snapshotSupersession
	otherBinding.Group = "browser.snapshot@b2"

	p := &supersessionPath{t: t}
	kept := p.snapshot("s1", "browser-1", "t1")
	p.call("s2", &otherAction, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1", "tab": "t1"})
	p.call("s3", &otherBinding, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1", "tab": "t1"})
	p.call("s4", nil, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1", "tab": "t1"})
	p.call("s5", &snapshotSupersession, models.ToolEntryError, models.ToolResultFailed, map[string]interface{}{"sessionId": "browser-1", "tab": "t1"})
	p.call("s6", &snapshotSupersession, models.ToolEntryRunning, "", nil)
	p.call("s7", &snapshotSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1"})
	p.call("s8", &snapshotSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1", "tab": ""})
	p.call("s9", &snapshotSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"sessionId": "browser-1", "tab": map[string]interface{}{"id": "t1"}})
	// A tool entry whose call is not on the path never renders, so it
	// supersedes nothing.
	p.add(&models.SessionEntry{StepID: "gone", Type: models.SessionEntryTool, State: models.ToolEntryCompleted, ToolCallID: "call-gone",
		Tool: &models.ToolEntry{Name: "action_browser_snapshot", Supersession: &snapshotSupersession, Result: &models.ToolResult{
			Status: models.ToolResultSucceeded, Content: []models.ContentPart{{Type: models.ContentPartJSON, Value: json.RawMessage(`{"output":{"sessionId":"browser-1","tab":"t1"}}`)}},
		}}})

	// Keys only: without pictures, the picture rule takes no part.
	for _, entry := range p.entries {
		if entry.Tool != nil && entry.Tool.Result != nil && len(entry.Tool.Result.Content) > 1 {
			entry.Tool.Result.Content = entry.Tool.Result.Content[:1]
		}
	}
	path := p.path()
	if superseded := supersededToolResults(path.Entries); len(superseded) != 0 {
		t.Fatalf("superseded = %v, want none", superseded)
	}
	requireVerbatim(t, renderSupersession(t, path)[kept.ID])
}

func TestSupersededViewIsDeterministicAndValid(t *testing.T) {
	p := &supersessionPath{t: t}
	for i := 1; i <= 4; i++ {
		p.snapshot(fmt.Sprintf("s%d", i), "browser-1", "t1")
	}
	first, err := ProjectSessionPath(context.Background(), p.path(), SessionRenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := ProjectSessionPath(context.Background(), p.path(), SessionRenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, again) {
		t.Fatal("the same path rendered two different views")
	}

	// A later snapshot changes only its predecessor's view.
	p.snapshot("s5", "browser-1", "t1")
	later, err := ProjectSessionPath(context.Background(), p.path(), SessionRenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range first {
		if i == len(first)-1 {
			if reflect.DeepEqual(first[i], later[i]) {
				t.Fatal("the predecessor of the new snapshot was not stubbed")
			}
			continue
		}
		if !reflect.DeepEqual(first[i], later[i]) {
			t.Fatalf("view %d changed when a later snapshot arrived", i)
		}
	}
}

func TestEstimatePathTokensCountsSupersededStubs(t *testing.T) {
	p := &supersessionPath{t: t}
	p.add(&models.SessionEntry{Type: models.SessionEntryUser, Tokens: 100, User: &models.UserEntry{Content: []models.ContentPart{{Type: models.ContentPartText, Text: "join"}}}})
	s1 := p.snapshot("s1", "browser-1", "t1")
	s1.Tokens = 2500
	s2 := p.snapshot("s2", "browser-1", "t1")
	s2.Tokens = 2400
	path := p.path()
	full := int64(0)
	for _, entry := range path.Entries {
		full += entry.Tokens
	}
	stub1 := supersededEntryTokens(s1, supersededResult{callID: "call-s2"})

	// No anchor: the prefix plus every entry, s1 at its stub size.
	if got := estimatePathTokens(path, "other"); got.Tokens != defaultPrefixTokens+full-s1.Tokens+stub1 {
		t.Fatalf("unanchored estimate = %d, want %d", got.Tokens, defaultPrefixTokens+full-s1.Tokens+stub1)
	}

	// Anchored on the step that called s2: its request sent s1 in full, and
	// s2 has superseded s1 since.
	anchor := path.Entries[3]
	anchor.Assistant.Limits = &models.AssistantModelLimits{PromptTokens: 20000}
	want := int64(20000) + anchor.Tokens + s2.Tokens - (s1.Tokens - stub1)
	if got := estimatePathTokens(path, "m"); got.AnchorEntryID != anchor.ID || got.Tokens != want {
		t.Fatalf("anchored estimate = %+v, want %d", got, want)
	}

	// A third snapshot after the anchor: s2 (after the anchor) counts at its
	// stub size; s1 was already superseded before it.
	s3 := p.snapshot("s3", "browser-1", "t1")
	s3.Tokens = 2600
	path = p.path()
	anchor = path.Entries[5]
	anchor.Assistant.Limits = &models.AssistantModelLimits{PromptTokens: 30000}
	stub2 := supersededEntryTokens(s2, supersededResult{callID: "call-s3"})
	want = 30000 + anchor.Tokens + s3.Tokens - (s2.Tokens - stub2)
	if got := estimatePathTokens(path, "m"); got.AnchorEntryID != anchor.ID || got.Tokens != want {
		t.Fatalf("estimate after a third snapshot = %+v, want %d", got, want)
	}
	anchor.Assistant.Limits = nil
	path.Entries[3].Assistant.Limits = &models.AssistantModelLimits{PromptTokens: 20000}
	// Anchored before s2 and s3: s1 was sent in full, s2 is after the anchor
	// and stubbed now, s3 is verbatim.
	want = 20000 + path.Entries[3].Tokens + (stub2) + path.Entries[5].Tokens + s3.Tokens - (s1.Tokens - stub1)
	if got := estimatePathTokens(path, "m"); got.AnchorEntryID != path.Entries[3].ID || got.Tokens != want {
		t.Fatalf("estimate anchored before two snapshots = %+v, want %d", got, want)
	}
}

var (
	screenSupersession = models.ToolSupersession{Group: "openseal.computer:screen@b1", Action: "screenshot", KeyFields: []string{"display"}}
	clickSupersession  = models.ToolSupersession{Group: "openseal.computer:screen@b1", Action: "click", KeyFields: []string{"display"}, ImagesOnly: true}
)

func TestImagesOnlyResultsKeepTheirRecord(t *testing.T) {
	p := &supersessionPath{t: t}
	shot := p.call("s1", &screenSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"display": 0, "width": 1280})
	click := p.call("s2", &clickSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"success": true, "display": 0})
	otherDisplay := p.call("s3", &clickSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"success": true, "display": 1})
	last := p.call("s4", &clickSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"success": true, "display": 0})

	tools := renderSupersession(t, p.path())
	// A click's picture replaces the screenshot before it, whole.
	if got := tools[shot.ID].Result.Content; len(got) != 1 || got[0].Text != supersededToolText("screenshot", "call-s2") {
		t.Fatalf("screenshot view = %+v", got)
	}
	// The next click's picture replaces only the first click's image: what
	// it did stays.
	got := tools[click.ID].Result.Content
	if len(got) != 2 || got[0].Type != models.ContentPartJSON || got[1].Text != supersededImageText("click", "call-s4") {
		t.Fatalf("click view = %+v", got)
	}
	// Another display's picture is replaced by the next picture all the
	// same: only the newest picture reaches the model.
	if got := tools[otherDisplay.ID].Result.Content; len(got) != 2 || got[1].Text != supersededImageText("click", "call-s4") {
		t.Fatalf("other display's click view = %+v", got)
	}
	if content := tools[last.ID].Result.Content; len(content) != 2 || !renderedPicture(content[1]) {
		t.Fatalf("last view = %+v, want its image", content)
	}

	// Its estimate drops the image and adds the note.
	by := supersededResult{callID: "call-s4", images: true}
	note := supersededImageText("click", "call-s4")
	want := click.Tokens - estimatedImageTokens + (int64(len(note))+estimatedBytesPerToken-1)/estimatedBytesPerToken
	if got := supersededEntryTokens(click, by); got != want {
		t.Errorf("images-only stub tokens = %d, want %d", got, want)
	}
}

func TestImagesOnlyResultWithoutAnImageHidesNothing(t *testing.T) {
	p := &supersessionPath{t: t}
	shot := p.call("s1", &screenSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"display": 0})
	blind := p.call("s2", &clickSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"success": true, "display": 0})
	blind.Tool.Result.Content = blind.Tool.Result.Content[:1]
	if superseded := supersededToolResults(p.path().Entries); len(superseded) != 0 {
		t.Fatalf("superseded = %v; a result without a picture must not hide %s", superseded, shot.ID)
	}
}

// An observation keeps its supersession key in a jsonb column, which
// refuses NUL: the key holds none and is valid JSON.
func TestSupersessionKeyIsStorableInJSONB(t *testing.T) {
	key, ok := SupersessionKey(&snapshotSupersession, map[string]interface{}{"sessionId": "s1", "tab": 2})
	if !ok {
		t.Fatal("expected a key")
	}
	encoded, err := json.Marshal(models.UserEntry{SupersessionKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(key, "\x00") || strings.Contains(string(encoded), `\u0000`) {
		t.Fatalf("key %q holds a NUL", key)
	}
	if !json.Valid([]byte(key)) {
		t.Fatalf("key %q is not JSON", key)
	}
	other, _ := SupersessionKey(&snapshotSupersession, map[string]interface{}{"sessionId": "s1", "tab": 3})
	if other == key {
		t.Fatal("different tabs share a key")
	}
}

// Every picture of the screen gives way to the next one, whatever its view
// or display, while a result keeps what it said; a failed result and an
// action outside the group hide nothing.
func TestOnlyTheNewestPictureOfAGroupRenders(t *testing.T) {
	screen := screenSupersession
	screen.KeyFields = []string{"display", "view"}
	click := clickSupersession
	click.KeyFields = []string{"display", "view"}
	p := &supersessionPath{t: t}
	full := p.call("s1", &screen, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"display": 0, "view": "full", "lines": "Inbox"})
	zoom := p.call("s2", &screen, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"display": 0, "view": "zoom"})
	p.call("s3", &screen, models.ToolEntryError, models.ToolResultFailed, map[string]interface{}{"display": 0, "view": "full"})
	p.call("s4", nil, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"display": 0, "view": "full"})
	clicked := p.call("s5", &click, models.ToolEntryCompleted, models.ToolResultSucceeded, map[string]interface{}{"success": true, "display": 0, "view": "full"})

	tools := renderSupersession(t, p.path())
	// The click's picture has the full screenshot's key: the keyed rule
	// replaces that screenshot whole.
	if got := tools[full.ID].Result.Content; len(got) != 1 || got[0].Text != supersededToolText("screenshot", "call-s5") {
		t.Fatalf("full screenshot view = %+v; want the stub naming the click", got)
	}
	// The zoom has another key: it keeps its text and loses its picture.
	if got := tools[zoom.ID].Result.Content; len(got) != 2 || got[0].Type != models.ContentPartJSON || got[1].Text != supersededImageText("screenshot", "call-s5") {
		t.Fatalf("zoom view = %+v; want its text and a note naming the click", got)
	}
	if got := tools[clicked.ID].Result.Content; len(got) != 2 || !renderedPicture(got[1]) {
		t.Fatalf("click view = %+v; want its picture", got)
	}
	images := 0
	for _, view := range tools {
		for _, part := range view.Result.Content {
			if renderedPicture(part) {
				images++
			}
		}
	}
	// The failed screenshot and the unstamped result keep theirs.
	if images != 3 {
		t.Fatalf("%d pictures render, want the click's, the failed call's and the unstamped one's", images)
	}
	if p.entries[1].Tool.Result.Content[1].Type != models.ContentPartImage {
		t.Fatal("rendering changed the stored result")
	}
}

// renderedPicture says whether part is a picture as a view without image
// input renders it.
func renderedPicture(part models.ContentPart) bool {
	return part.Type == models.ContentPartImage || strings.HasPrefix(part.Text, "[image omitted:")
}
