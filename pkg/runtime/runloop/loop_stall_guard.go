package runloop

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
)

// The stall guard tells a Run that keeps calling without getting anywhere
// that it seems stuck. The repeat guard (D9) only sees the same call made
// again; a Run reading a chat by zooming into strip after strip of the
// screen makes a different call every time and never moves on. A tool
// says in its result when a call made no progress
// (capability.ResultProgressField), so the rule stays the tool's and this
// guard stays the same for every tool and model. It only adds a note: the
// model decides to change its approach or to stop and say what is in the
// way; nothing is refused or killed.

// stallLimit is how many calls in a row without progress make the next
// step hear that the Run seems stuck, and again after each as many more.
const stallLimit = 6

// stallNoteTextFormat is the note's model-facing text.
const stallNoteTextFormat = "Your last {n} tool calls made no progress: each showed or did nothing new. You seem stuck. " +
	"Change your approach now, or stop and say plainly what is in the way."

// StallNoteSourceKey is the logical and dedupe key of the stall note
// written after tool entry toolEntryID.
func StallNoteSourceKey(toolEntryID string) string { return "stall-note:" + toolEntryID }

func stallNoteText(streak int) string {
	return strings.ReplaceAll(stallNoteTextFormat, "{n}", strconv.Itoa(streak))
}

// callProgress is what a finished tool entry's result says of its
// progress: the ResultProgressField of a governed call's output, or of the
// result itself; "" when it says nothing, which is progress.
func callProgress(entry *models.SessionEntry) string {
	if entry.Tool == nil || entry.Tool.Result == nil {
		return ""
	}
	for _, part := range entry.Tool.Result.Content {
		if part.Type != models.ContentPartJSON || len(part.Value) == 0 {
			continue
		}
		var value struct {
			Progress string `json:"progress"`
			Output   struct {
				Progress string `json:"progress"`
			} `json:"output"`
		}
		if json.Unmarshal(part.Value, &value) != nil {
			continue
		}
		if value.Output.Progress != "" {
			return value.Output.Progress
		}
		return value.Progress
	}
	return ""
}

// stallStreak is how many finished calls in a row at the end of entries
// (sequence order) made no progress, leaving out the entries skip says.
// A user message or a call that made progress starts it again; a call that
// only moved the view neither counts nor ends it; an open call is not
// finished and is passed over.
func stallStreak(entries []*models.SessionEntry, skip func(*models.SessionEntry) bool) int {
	streak := 0
	for _, entry := range entries {
		if entry == nil || (skip != nil && skip(entry)) {
			continue
		}
		switch entry.Type {
		case models.SessionEntryUser:
			streak = 0
		case models.SessionEntryTool:
			if !entry.State.Terminal() || entry.State == models.ToolEntryInterrupted {
				continue
			}
			switch callProgress(entry) {
			case capability.ResultProgressNone:
				streak++
			case capability.ResultProgressMoved:
			default:
				streak = 0
			}
		}
	}
	return streak
}

// stallNote is the note after a finished step, when its calls took the
// Run's streak without progress to stallLimit, or to another multiple of
// it: after is the step's last tool entry, which the note follows.
func stallNote(entries, step []*models.SessionEntry) (text string, streak int, after *models.SessionEntry, ok bool) {
	if len(step) == 0 {
		return "", 0, nil, false
	}
	inStep := make(map[string]bool, len(step))
	for _, entry := range step {
		inStep[entry.ID] = true
		if after == nil || entry.Sequence > after.Sequence {
			after = entry
		}
	}
	before := stallStreak(entries, func(entry *models.SessionEntry) bool { return inStep[entry.ID] })
	streak = stallStreak(entries, nil)
	if streak < stallLimit || streak/stallLimit <= before/stallLimit {
		return "", 0, nil, false
	}
	return stallNoteText(streak), streak, after, true
}

// stallNoteEntry is the note entry for a stall after tool entry after.
func (g *loopRepeatGuard) stallNoteEntry(after *models.SessionEntry, text string, streak int) *models.SessionEntry {
	key := StallNoteSourceKey(after.ID)
	data, _ := json.Marshal(map[string]interface{}{"toolEntryId": after.ID, "toolCallId": after.ToolCallID, "callsWithoutProgress": streak})
	note := &models.SessionEntry{
		ID: models.SessionEntryID(g.cfg.Run.SessionID, key), Scope: g.cfg.Run.Scope, SessionID: g.cfg.Run.SessionID,
		RunID: g.cfg.Run.ID, StepID: after.StepID, Step: after.Step, Type: models.SessionEntryNote, SourceKey: key,
		Note: &models.NoteEntry{Kind: models.NoteRepeat, Text: text, Data: data},
	}
	note.Tokens = modelstep.EstimateEntryTokens(note)
	return note
}
