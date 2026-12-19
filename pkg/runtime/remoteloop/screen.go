package remoteloop

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/runloop"
)

// Screen is what the remote's screen showed as its steps began: the
// windows on it and, for a model that takes pictures, a screenshot. The
// first step's model call sees it right after the request, as an
// observation entry (models.UserEntryObservation), so the model knows what
// is open without spending a step to look. It is taken once per lease:
// steps made again on the person's later words keep it.
type Screen struct {
	TakenAt time.Time `json:"takenAt"`
	// Windows are the windows on the screen, the focused one marked.
	Windows []Window `json:"windows,omitempty"`
	// Picture is the output of the remote's screenshot action (modelMedia,
	// size, note), as a model's screenshot call gets it; nil without one.
	Picture map[string]interface{} `json:"picture,omitempty"`
}

// Window is a window on the remote's screen.
type Window struct {
	App     string `json:"app,omitempty"`
	Title   string `json:"title,omitempty"`
	Focused bool   `json:"focused,omitempty"`
}

// Bounds of a Screen: more windows are refused, longer names are cut when
// the text is written.
const (
	maxScreenWindows = 64
	maxShownWindows  = 24
	maxWindowApp     = 80
	maxWindowTitle   = 160
)

// screenCallID is the tool call id the screen's picture is kept under: its
// action call is models.LoopActionCallID(run, step, screenCallID).
const screenCallID = "start-screen"

// screenshotTool is the frame's screenshot action the remote runs itself,
// nil when it has none.
func (f *Frame) screenshotTool() *ToolAction {
	for i := range f.Actions {
		if a := f.Actions[i]; a.Here && a.Action.SkillID == computer.SkillID && a.Action.Action == computer.Screenshot {
			return &f.Actions[i]
		}
	}
	return nil
}

// StartScreen is screen as the frame's first step may carry it: its
// picture only when the model takes pictures and the remote runs
// screenshots itself; nil when nothing is left to show.
func (f *Frame) StartScreen(screen *Screen) *Screen {
	if screen == nil {
		return nil
	}
	kept := *screen
	if len(kept.Windows) > maxScreenWindows {
		kept.Windows = kept.Windows[:maxScreenWindows]
	}
	if !f.ImageInput || f.screenshotTool() == nil {
		kept.Picture = nil
	}
	if len(kept.Windows) == 0 && kept.Picture == nil {
		return nil
	}
	return &kept
}

// checkScreen checks a step's screen against the frame: only the first
// step carries one, and a picture only when the frame lets the model see
// one, holding an image.
func checkScreen(frame *Frame, step *Step) error {
	screen := step.Screen
	if screen == nil {
		return nil
	}
	if step.Index != 0 {
		return fmt.Errorf("step %d carries the start screen; only the first step does", step.Index)
	}
	if len(screen.Windows) > maxScreenWindows {
		return fmt.Errorf("the start screen lists %d windows (at most %d)", len(screen.Windows), maxScreenWindows)
	}
	if len(screen.Windows) == 0 && screen.Picture == nil {
		return errors.New("the start screen is empty")
	}
	if screen.Picture == nil {
		return nil
	}
	if !frame.ImageInput || frame.screenshotTool() == nil {
		return errors.New("the start screen has a picture the model may not see")
	}
	return nil
}

// observation is the entry the Run keeps of step's screen, and the action
// call of its picture (nil without one), recorded as step stepID: the
// remote appends the same entry before its first model call, the host
// stores it before the step.
func observation(frame *Frame, step *Step, stepID, sessionID string, now time.Time) (*models.SessionEntry, *models.ActionCall, error) {
	screen := step.Screen
	sequence := frame.FirstStep + int64(step.Index)
	content := []models.ContentPart{{Type: models.ContentPartText, Text: screenText(screen)}}
	var call *models.ActionCall
	if screen.Picture != nil {
		var err error
		if call, err = screenCall(frame, screen, stepID, sequence, now); err != nil {
			return nil, nil, err
		}
		_, result := runloop.RenderActionCallResult(call)
		images := 0
		for _, part := range result.Content {
			if part.Type == models.ContentPartImage {
				content = append(content, part)
				images++
			}
		}
		if images == 0 {
			return nil, nil, errors.New("the start screen's picture holds no image")
		}
	}
	// A later screenshot of the same display replaces this picture in the
	// model's view, as it replaces an earlier screenshot (render R5).
	screenKey := ""
	if call != nil {
		action := frame.screenshotTool().Action
		screenKey, _ = modelstep.SupersessionKey(runloop.ToolSupersession(&action), screen.Picture)
	}
	key := models.ObservationSourceKey(stepID)
	entry := &models.SessionEntry{
		ID: models.SessionEntryID(sessionID, key), Scope: frame.Scope, SessionID: sessionID, RunID: frame.RunID,
		Step: sequence, Type: models.SessionEntryUser, SourceKey: key, Revision: 1, CreatedAt: now, UpdatedAt: now,
		User: &models.UserEntry{Origin: models.UserEntryObservation, Author: models.SessionAuthor{Type: "service", ID: "computer"}, Content: content,
			SupersessionKey: screenKey},
	}
	entry.Tokens = modelstep.EstimateEntryTokens(entry)
	if err := entry.Validate(); err != nil {
		return nil, nil, err
	}
	return entry, call, nil
}

// screenCall is the finished screenshot call the remote ran for the
// screen's picture, as a model's screenshot call it ran is kept.
func screenCall(frame *Frame, screen *Screen, stepID string, sequence int64, now time.Time) (*models.ActionCall, error) {
	tool := frame.screenshotTool()
	if tool == nil {
		return nil, errors.New("the frame has no screenshot the remote runs")
	}
	action := tool.Action
	taken := screen.TakenAt
	if taken.IsZero() || taken.After(now) {
		taken = now
	}
	ac := &models.ActionCall{
		ID: models.LoopActionCallID(frame.RunID, sequence, screenCallID), Scope: frame.Scope, RunID: frame.RunID, TurnID: stepID,
		DeploymentID: action.DeploymentID, BindingID: action.BindingID, BindingRevision: action.BindingRevision,
		SkillID: action.SkillID, SkillVersion: action.Version, Action: action.Action,
		Origin: models.ActionOriginLoop, Execution: models.ActionExecutionLoop,
		Status: models.ActionCallStatusSucceeded, Risk: action.Risk, SideEffect: action.SideEffect,
		Arguments: action.ActionInput(map[string]interface{}{}), IdempotencyKey: runloop.ModelToolCallKey(stepID, screenCallID),
		Attempt: 1, MaxAttempts: 1, AvailableAt: now, Output: screen.Picture, Revision: 1,
		CreatedAt: now, UpdatedAt: now, StartedAt: &taken, CompletedAt: &taken,
	}
	ac.InvocationDigest = models.ComputeActionInvocationDigest(ac)
	if err := ac.Validate(); err != nil {
		return nil, err
	}
	return ac, nil
}

// screenText is the screen in words: what it is, the focused window, the
// others, and how the picture's pixels are used.
func screenText(screen *Screen) string {
	var text strings.Builder
	text.WriteString(computer.ScreenAtStart + ": this computer's screen as you started, before any of your actions")
	if screen.Picture != nil {
		text.WriteString(" (screenshot below)")
	}
	text.WriteString(".")
	var others []string
	for _, window := range screen.Windows {
		name := windowName(window)
		if name == "" {
			continue
		}
		if window.Focused {
			text.WriteString("\nFocused window: " + name)
			continue
		}
		if len(others) < maxShownWindows {
			others = append(others, name)
		}
	}
	if len(others) > 0 {
		text.WriteString("\nOther windows: " + strings.Join(others, "; "))
	}
	if note, _ := screen.Picture["note"].(string); strings.TrimSpace(note) != "" {
		text.WriteString("\nScreenshot: " + strings.TrimSpace(models.TruncateUTF8(note, 400)))
	}
	return text.String()
}

// windowName is a window as the text names it: its app, then its title.
func windowName(window Window) string {
	app := strings.TrimSpace(models.TruncateUTF8(oneLine(window.App), maxWindowApp))
	title := strings.TrimSpace(models.TruncateUTF8(oneLine(window.Title), maxWindowTitle))
	switch {
	case app == "" || strings.EqualFold(app, title):
		return title
	case title == "":
		return app
	}
	return app + " — " + title
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
