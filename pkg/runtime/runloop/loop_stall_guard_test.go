package runloop

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
)

// stallLog builds a Run's session entries: one finished governed call per
// progress value ("" says nothing, so it made progress), "user" for a
// message from the person.
func stallLog(progress ...string) []*models.SessionEntry {
	entries := make([]*models.SessionEntry, 0, len(progress))
	for i, value := range progress {
		id := fmt.Sprintf("e_%d", i+1)
		if value == "user" {
			entries = append(entries, &models.SessionEntry{ID: id, Sequence: int64(i + 1), Type: models.SessionEntryUser})
			continue
		}
		output := map[string]interface{}{"width": 1024}
		if value != "" {
			output[capability.ResultProgressField] = value
		}
		encoded, _ := json.Marshal(map[string]interface{}{"evidenceRef": "action-call:" + id, "output": output})
		entries = append(entries, &models.SessionEntry{
			ID: id, Sequence: int64(i + 1), Step: int64(i + 1), Type: models.SessionEntryTool, State: models.ToolEntryCompleted,
			Tool: &models.ToolEntry{Result: &models.ToolResult{Status: models.ToolResultSucceeded,
				Content: []models.ContentPart{{Type: models.ContentPartJSON, Value: encoded}}}},
		})
	}
	return entries
}

const (
	stalled  = capability.ResultProgressNone
	scrolled = capability.ResultProgressMoved
)

// Zooming in again and again, with scrolls between, counts up to the limit;
// the scrolls neither count nor start it again.
func TestStallStreakCountsCallsWithoutProgress(t *testing.T) {
	entries := stallLog("", stalled, stalled, scrolled, stalled, scrolled, stalled, stalled)
	if got := stallStreak(entries, nil); got != 5 {
		t.Fatalf("streak = %d, want 5", got)
	}
	// A call that made progress, or a message from the person, starts it
	// again.
	if got := stallStreak(stallLog(stalled, stalled, stalled, "", stalled), nil); got != 1 {
		t.Fatalf("after progress = %d, want 1", got)
	}
	if got := stallStreak(stallLog(stalled, stalled, stalled, "user", stalled), nil); got != 1 {
		t.Fatalf("after a message = %d, want 1", got)
	}
}

// The step that takes the streak to six gets the note, once; the next
// step without progress gets stalled until the streak reaches twelve.
func TestStallNoteFollowsTheStepThatReachesTheLimit(t *testing.T) {
	entries := stallLog(stalled, stalled, scrolled, stalled, stalled, stalled, stalled)
	text, streak, after, ok := stallNote(entries, entries[6:])
	if !ok || streak != stallLimit || after.ID != "e_7" {
		t.Fatalf("note = %v %d %v", ok, streak, after)
	}
	if !strings.Contains(text, "last 6 tool calls made no progress") || !strings.Contains(text, "Change your approach") ||
		!strings.Contains(text, "say plainly what is in the way") {
		t.Fatalf("text = %q", text)
	}
	entries = stallLog(stalled, stalled, scrolled, stalled, stalled, stalled, stalled, stalled)
	if _, _, _, ok := stallNote(entries, entries[7:]); ok {
		t.Fatal("a seventh call without progress got the note again")
	}
	entries = stallLog(stalled, stalled, stalled, stalled, stalled, "", stalled)
	if _, _, _, ok := stallNote(entries, entries[6:]); ok {
		t.Fatal("a Run that made progress got the note")
	}
}

// A tool that says nothing about progress never stalls a Run.
func TestCallsThatSayNothingNeverStall(t *testing.T) {
	entries := stallLog("", "", "", "", "", "", "", "")
	if _, _, _, ok := stallNote(entries, entries[7:]); ok {
		t.Fatal("calls without a progress field stalled the Run")
	}
}
