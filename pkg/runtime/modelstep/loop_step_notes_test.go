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

// actPath is a Run of n click steps on one screen: each result has a
// picture, and only the newest one's renders.
func actPath(t *testing.T, n int) *supersessionPath {
	p := &supersessionPath{t: t}
	p.add(&models.SessionEntry{Type: models.SessionEntryUser, User: &models.UserEntry{Origin: models.UserEntryChannelMessage,
		Content: []models.ContentPart{{Type: models.ContentPartText, Text: "make a cone"}}, MessageID: "m1"}})
	for i := 1; i <= n; i++ {
		p.call(fmt.Sprintf("s%d", i), &clickSupersession, models.ToolEntryCompleted, models.ToolResultSucceeded,
			map[string]interface{}{"display": 0, "success": true, "outcome": fmt.Sprintf("All %d steps done.", i),
				"note": "x and y everywhere are this screenshot's pixels until the next full screenshot, which a long note says"})
		assistant := p.entries[len(p.entries)-2].Assistant
		assistant.Provider, assistant.SystemDigest, assistant.ToolsDigest = models.ModelStepProviderResponses, "sha256:aa", "sha256:bb"
		assistant.StopReason, assistant.Usage = models.ModelStopToolCalls, models.ModelStepUsage{Attempts: 1}
		assistant.ToolCalls[0].Arguments = json.RawMessage(fmt.Sprintf(
			`{"app":"Blender","steps":[{"op":"click","x":%d,"y":20},{"op":"type","text":"Add Cone"}],"expect":[{"window":"Blender"}]}`, i))
	}
	return p
}

func renderSteps(t *testing.T, path *models.AgentSessionPath, full int) []models.SessionEntryView {
	t.Helper()
	views, err := ProjectSessionPath(context.Background(), path, SessionRenderOptions{FullSteps: full})
	if err != nil {
		t.Fatal(err)
	}
	req := models.ModelStepRequest{
		APIVersion: models.ModelStepAPIVersion, Purpose: models.ModelStepPurposeStep, Scope: models.Scope{Kind: "tenant", ID: "t1"},
		RunID: "run-1", StepID: "step-1", SessionID: "ses_1", AgentID: "agent-1", DefinitionID: "def-1", DefinitionVersion: "1",
		System:  models.ModelStepSystem{Sections: []models.ModelStepSystemSection{{ID: "reflex_rules", Title: "Reflex", Text: "Act."}}},
		Entries: views,
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	return views
}

func stepNotes(views []models.SessionEntryView) []string {
	var notes []string
	for _, view := range views {
		if isStepNote(view) {
			notes = append(notes, view.Note.Text)
		}
	}
	return notes
}

func TestOlderStepsRenderAsLinesMovingInBlocks(t *testing.T) {
	if notes := stepNotes(renderSteps(t, actPath(t, 5).path(), 3)); len(notes) != 0 {
		t.Fatalf("5 steps with 3 full: notes %q, want none", notes)
	}

	six := renderSteps(t, actPath(t, 6).path(), 3)
	notes := stepNotes(six)
	if len(notes) != 1 || strings.Count(notes[0], "\n- ") != 3 {
		t.Fatalf("6 steps: notes %q, want one note with steps 1-3", notes)
	}
	want := `- action_browser_snapshot app=Blender steps=[op=click x=1 y=20, op=type text="Add Cone"] expect=[window=Blender] → display=0 outcome="All 1 steps done." success=true`
	if !strings.Contains(notes[0], want) {
		t.Fatalf("note = %q, want the line %q", notes[0], want)
	}
	assistants := 0
	for _, view := range six {
		if view.Type == models.SessionEntryAssistant {
			assistants++
		}
	}
	if assistants != 3 {
		t.Fatalf("6 steps: %d whole steps, want 3", assistants)
	}

	// Until the next block, a new step only adds to the request: every
	// view before the newest step's is the one the step before sent, but
	// the previous picture, which the new one replaces.
	for n := 7; n <= 8; n++ {
		before := renderSteps(t, actPath(t, n-1).path(), 3)
		after := renderSteps(t, actPath(t, n).path(), 3)
		for i := 0; i < len(before)-1; i++ {
			if !reflect.DeepEqual(before[i], after[i]) {
				t.Fatalf("step %d rewrote view %d (%s)", n, i, before[i].ID)
			}
		}
	}

	// The next block appends lines to the same note.
	nine := stepNotes(renderSteps(t, actPath(t, 9).path(), 3))
	if len(nine) != 1 || strings.Count(nine[0], "\n- ") != 6 || !strings.HasPrefix(nine[0], notes[0]) {
		t.Fatalf("9 steps: notes %q, want one note extending %q", nine, notes[0])
	}
}

func TestShortenedStepsLeaveTheStoredEntries(t *testing.T) {
	p := actPath(t, 9)
	path := p.path()
	stored, err := json.Marshal(path.Entries)
	if err != nil {
		t.Fatal(err)
	}
	renderSteps(t, path, 3)
	again, err := json.Marshal(path.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != string(again) {
		t.Fatal("rendering changed the stored entries")
	}
	if full := renderSteps(t, path, 0); len(stepNotes(full)) != 0 {
		t.Fatal("FullSteps 0 shortened steps")
	}
}

func TestAStepWithAPictureTheModelSeesStaysWhole(t *testing.T) {
	p := actPath(t, 7)
	// A step after the clicks that brings no picture of the screen: the
	// third click's picture is still the newest one.
	for i := 4; i <= 7; i++ {
		tool := p.entries[2*i]
		tool.Tool.Supersession = nil
		tool.Tool.Result.Content = tool.Tool.Result.Content[:1]
	}
	views := renderSteps(t, p.path(), 3)
	if notes := stepNotes(views); len(notes) != 0 {
		t.Fatalf("notes %q, want none: step 3 holds the picture", notes)
	}
}

func TestFailedStepLineSaysWhatWentWrong(t *testing.T) {
	p := actPath(t, 6)
	tool := p.entries[2]
	tool.State = models.ToolEntryError
	tool.Tool.Result = &models.ToolResult{Status: models.ToolResultFailed, IsError: true, Content: []models.ContentPart{{Type: models.ContentPartJSON,
		Value: json.RawMessage(`{"status":"failed","error":"expect_failed","message":"Step 2 done, but the window Blender was not focused after it, as the expect said it would be."}`)}}}
	notes := stepNotes(renderSteps(t, p.path(), 3))
	if len(notes) != 1 || !strings.Contains(notes[0], `→ failed: status=failed error=expect_failed message="Step 2 done, but the window Blender`) {
		t.Fatalf("notes %q, want the failure", notes)
	}
}
