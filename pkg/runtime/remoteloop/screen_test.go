package remoteloop

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep"
	"github.com/axiom-studio/openseal/pkg/runtime/modelstep/modelsteptest"
)

// screenFrame is testFrame with a screenshot the remote runs and a model
// that takes pictures.
func screenFrame() *Frame {
	frame := testFrame()
	frame.ImageInput = true
	frame.Actions = append(frame.Actions, ToolAction{Tool: "computer_screenshot", Here: true, Action: capability.ModelAction{
		Name: "screenshot", DeploymentID: "agent-1", SkillID: "openseal.computer", Version: "1.0.0", Action: "screenshot",
		InputSchema: map[string]interface{}{"type": "object"}, Risk: capability.RiskLevelRead, SideEffect: capability.SideEffectRead,
	}})
	return frame
}

func testScreen(t *testing.T) *Screen {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 32, 18))
	for i := range picture.Pix {
		picture.Pix[i] = 0xff
	}
	picture.Set(3, 3, color.Black)
	var data bytes.Buffer
	if err := jpeg.Encode(&data, picture, nil); err != nil {
		t.Fatal(err)
	}
	return &Screen{
		TakenAt: time.Unix(1700000000, 0).UTC(),
		Windows: []Window{{App: "Spotify", Title: "Spotify Premium"}, {App: "Firefox", Title: "Inbox (3) - Gmail", Focused: true}},
		Picture: map[string]interface{}{
			"modelMedia": map[string]interface{}{"mediaType": "image/jpeg", "contentBase64": base64.StdEncoding.EncodeToString(data.Bytes())},
			"width":      32, "height": 18, "view": "full",
			"note": "click, move, drag, scroll, act steps and screenshot regions take x 0–31 and y 0–17 in this screenshot's pixels until the next full screenshot.",
		},
	}
}

// screenView is the rendered observation entry of entries, nil when none.
func screenView(entries []models.SessionEntryView) *models.UserEntryView {
	for _, entry := range entries {
		if entry.User != nil && len(entry.User.Content) > 0 && strings.HasPrefix(entry.User.Content[0].Text, "Screen at start") {
			return entry.User
		}
	}
	return nil
}

func countScreens(entries []models.SessionEntryView) int {
	n := 0
	for _, entry := range entries {
		if entry.User != nil && len(entry.User.Content) > 0 && strings.HasPrefix(entry.User.Content[0].Text, "Screen at start") {
			n++
		}
	}
	return n
}

func TestDriverShowsTheScreenToTheFirstModelCallAfterTheRequest(t *testing.T) {
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		if len(req.Entries) < 3 {
			return modelsteptest.StepResult(req, "", keyCall("call-1"))
		}
		return modelsteptest.StepResult(req, "")
	}}
	recorder := &memoryRecorder{}
	driver := &Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Screen: testScreen(t)}
	if end, err := driver.Run(context.Background(), screenFrame()); err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	first := host.Requests[0].Entries
	if len(first) != 2 || first[0].User == nil || first[0].User.Content[0].Text != "open the downloads folder" {
		t.Fatalf("first request %+v; want the request, then the screen", first)
	}
	view := screenView(first)
	if view == nil {
		t.Fatal("the first model call does not see the screen")
	}
	text := view.Content[0].Text
	for _, want := range []string{"(screenshot below)", "Focused window: Firefox — Inbox (3) - Gmail", "Other windows: Spotify — Spotify Premium", "x 0–31"} {
		if !strings.Contains(text, want) {
			t.Fatalf("screen text %q lacks %q", text, want)
		}
	}
	if len(view.Content) != 2 || view.Content[1].Type != models.ContentPartImage || view.Content[1].DataBase64 == "" {
		t.Fatalf("screen content %+v; want the text and the picture", view.Content)
	}
	if countScreens(host.Requests[1].Entries) != 1 {
		t.Fatal("the next step must still see the screen, once")
	}
	if recorder.steps[0].Screen == nil || recorder.steps[1].Screen != nil {
		t.Fatalf("screens recorded %v, %v; want it on the first step only", recorder.steps[0].Screen, recorder.steps[1].Screen)
	}
}

func TestDriverShowsOnlyTheWindowsToAModelWithoutPictures(t *testing.T) {
	frame := screenFrame()
	frame.ImageInput = false
	end, _, recorder, host := driveWithScreen(t, frame, testScreen(t))
	if end != EndFinished {
		t.Fatalf("end %q", end)
	}
	view := screenView(host.Requests[0].Entries)
	if view == nil || len(view.Content) != 1 || strings.Contains(view.Content[0].Text, "screenshot") || !strings.Contains(view.Content[0].Text, "Focused window: Firefox") {
		t.Fatalf("screen %+v; want the windows in words only", view)
	}
	if recorder.steps[0].Screen == nil || recorder.steps[0].Screen.Picture != nil {
		t.Fatalf("recorded screen %+v; want no picture", recorder.steps[0].Screen)
	}
}

func driveWithScreen(t *testing.T, frame *Frame, screen *Screen) (EndReason, *countingCalls, *memoryRecorder, *modelsteptest.RecordingStepHost) {
	t.Helper()
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult { return modelsteptest.StepResult(req, "") }}
	calls, recorder := &countingCalls{}, &memoryRecorder{}
	end, err := (&Driver{Host: host, Calls: calls, Journal: &memoryJournal{}, Recorder: recorder, Screen: screen}).Run(context.Background(), frame)
	if err != nil {
		t.Fatal(err)
	}
	return end, calls, recorder, host
}

func TestDriverKeepsTheScreenWhenItMakesTheFirstStepAgain(t *testing.T) {
	inbox := &queuedInbox{}
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		return modelsteptest.StepResult(req, "")
	}}
	listened := 0
	listening := func(context.Context, *Frame) (bool, error) {
		listened++
		if listened == 1 {
			inbox.messages = []models.AgentRunIntervention{followUp("i1", "Spotify")}
			return true, nil
		}
		return false, nil
	}
	recorder := &memoryRecorder{}
	driver := &Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Inbox: inbox, Listening: listening, Screen: testScreen(t)}
	if end, err := driver.Run(context.Background(), screenFrame()); err != nil || end != EndFinished {
		t.Fatalf("end %q, err %v", end, err)
	}
	second := host.Requests[1].Entries
	if countScreens(second) != 1 || second[len(second)-1].User == nil || second[len(second)-1].User.Content[0].Text == "" {
		t.Fatalf("second request %+v; want the screen once, then the new words", second)
	}
	if screenView(second[len(second)-1:]) != nil {
		t.Fatal("the new words must follow the screen")
	}
	if len(recorder.steps) != 1 || recorder.steps[0].Screen == nil || len(recorder.steps[0].Steering) != 1 {
		t.Fatalf("steps %+v; want the step made again with the screen and the words", recorder.steps)
	}
}

func TestKeeperStoresTheScreenAsTheRemoteShowedIt(t *testing.T) {
	frame := screenFrame()
	// The run is stopped as its second step is asked for, so it keeps one.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	asked := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		if asked++; asked > 1 {
			stop()
		}
		return modelsteptest.StepResult(req, "", keyCall("call-1"))
	}}
	recorder := &memoryRecorder{}
	driver := &Driver{Host: host, Calls: &countingCalls{}, Journal: &memoryJournal{}, Recorder: recorder, Screen: testScreen(t)}
	if _, err := driver.Run(ctx, frame); err != nil {
		t.Fatal(err)
	}
	store := newKeeperStore()
	calls, err := (&Keeper{Store: store}).Keep(context.Background(), frame, recorder.steps[:1])
	if err != nil {
		t.Fatal(err)
	}
	write := store.wrote[0].Steps[0]
	if len(write.Observed) != 1 || write.Observed[0].User.Origin != models.UserEntryObservation {
		t.Fatalf("observed %+v; want the screen before the step", write.Observed)
	}
	screenID := models.LoopActionCallID("run-1", 1, screenCallID)
	if len(calls) != 2 || calls[0].ID != screenID || calls[0].Action != "screenshot" || calls[0].Output["modelMedia"] == nil {
		t.Fatalf("calls %+v; want the screen's screenshot kept like the remote's other calls", calls)
	}
	// The host renders what the remote's model call saw.
	byID := map[string]*models.ActionCall{}
	for _, call := range calls {
		byID[call.ID] = call
	}
	path := frame.Path.SessionPath()
	entries := append(append([]*models.SessionEntry{}, path.Entries...), write.Observed...)
	for i, entry := range entries {
		entry.Sequence = int64(i + 1)
	}
	path.Entries = entries
	views, err := modelstep.ProjectSessionPath(context.Background(), path, modelstep.SessionRenderOptions{ImageInput: true, Actions: actionCalls(byID)})
	if err != nil {
		t.Fatal(err)
	}
	host.Requests[0].Entries[1].Sequence = views[1].Sequence
	kept, seen := screenView(views), screenView(host.Requests[0].Entries)
	if kept == nil || kept.Content[0].Text != seen.Content[0].Text || kept.Content[1].DataBase64 != seen.Content[1].DataBase64 {
		t.Fatalf("host renders %+v, the remote saw %+v", kept, seen)
	}
}

type actionCalls map[string]*models.ActionCall

func (c actionCalls) GetActionCall(_ context.Context, _ models.Scope, id string) (*models.ActionCall, error) {
	if call, ok := c[id]; ok {
		return call, nil
	}
	return nil, models.ErrActionNotFound
}

func TestCheckStepsRefusesAScreenOutOfPlace(t *testing.T) {
	assistant := modelsteptest.StepResult(models.ModelStepRequest{}, "", keyCall("call-1")).Assistant
	acted := Step{Index: 0, Assistant: assistant, Results: []CallResult{{ToolCallID: "call-1", Output: map[string]interface{}{"ok": true}}}}
	later := Step{Index: 1, Assistant: modelsteptest.StepResult(models.ModelStepRequest{}, "").Assistant, Screen: &Screen{Windows: []Window{{Title: "x"}}}}
	if err := CheckSteps(screenFrame(), []Step{acted, later}); err == nil {
		t.Fatal("a screen on a later step must be refused")
	}
	blind := screenFrame()
	blind.ImageInput = false
	acted.Screen = testScreen(t)
	if err := CheckSteps(blind, []Step{acted}); err == nil {
		t.Fatal("a picture for a model without pictures must be refused")
	}
	if err := CheckSteps(screenFrame(), []Step{acted}); err != nil {
		t.Fatalf("the first step's screen: %v", err)
	}
}

func TestOnlyTheNewestScreenKeepsItsPicture(t *testing.T) {
	frame := screenFrame()
	now := time.Unix(1700000000, 0).UTC()
	byID := actionCalls{}
	path := frame.Path.SessionPath()
	for i, stepID := range []string{"step-a", "step-b"} {
		step := &Step{Index: i, Screen: testScreen(t)}
		entry, call, err := observation(frame, step, stepID, "session-1", now)
		if err != nil {
			t.Fatal(err)
		}
		byID[call.ID] = call
		entry.Sequence = int64(len(path.Entries) + 1)
		path.Entries = append(path.Entries, entry)
	}
	views, err := modelstep.ProjectSessionPath(context.Background(), path, modelstep.SessionRenderOptions{ImageInput: true, Actions: byID})
	if err != nil {
		t.Fatal(err)
	}
	older, newer := views[1].User.Content, views[2].User.Content
	if hasPicture(older) || !strings.HasPrefix(older[0].Text, "Screen at start") {
		t.Fatalf("older screen %+v; want its text without its picture", older)
	}
	if newer[len(newer)-1].Type != models.ContentPartImage {
		t.Fatalf("newer screen %+v; want its picture", newer)
	}
}

// hasPicture reports whether content holds an image.
func hasPicture(content []models.ContentPart) bool {
	for _, part := range content {
		if part.Type == models.ContentPartImage {
			return true
		}
	}
	return false
}

// screenshotCalls answers every call with a screenshot of the screen.
type screenshotCalls struct{ picture map[string]interface{} }

func (c screenshotCalls) Run(context.Context, string, string, map[string]interface{}) (map[string]interface{}, error) {
	return c.picture, nil
}

func TestANewScreenshotReplacesTheStartScreensPicture(t *testing.T) {
	newScreenshotReplacesTheStartScreen(t, "full")
}

// A zoomed screenshot has another key than the start screen's full one,
// and still replaces its picture: only the newest picture is sent.
func TestAZoomReplacesTheStartScreensPicture(t *testing.T) {
	newScreenshotReplacesTheStartScreen(t, "zoom")
}

func newScreenshotReplacesTheStartScreen(t *testing.T, view string) {
	t.Helper()
	frame := screenFrame()
	for i := range frame.Actions {
		if frame.Actions[i].Tool == "computer_screenshot" {
			frame.Actions[i].Action.Supersedes = &capability.ResultSupersession{KeyFields: []string{"display", "view"}, Group: "screen"}
		}
	}
	screen := testScreen(t)
	screen.Picture["display"] = 0
	n := 0
	host := &modelsteptest.RecordingStepHost{Reply: func(req models.ModelStepRequest) models.ModelStepResult {
		n++
		if n == 1 {
			return modelsteptest.StepResult(req, "", models.ModelToolCall{ID: "s1", Name: "computer_screenshot", Arguments: []byte(`{}`)})
		}
		return modelsteptest.StepResult(req, "")
	}}
	shot := map[string]interface{}{}
	for k, v := range screen.Picture {
		shot[k] = v
	}
	shot["view"] = view
	driver := &Driver{Host: host, Calls: screenshotCalls{picture: shot}, Journal: &memoryJournal{}, Recorder: &memoryRecorder{}, Screen: screen}
	if _, err := driver.Run(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	second := host.Requests[1].Entries
	start := screenView(second)
	if start == nil || hasPicture(start.Content) {
		t.Fatalf("start screen %+v; want its picture replaced by the screenshot's", start)
	}
	images := 0
	for _, entry := range second {
		if entry.Tool != nil {
			for _, part := range entry.Tool.Result.Content {
				if part.Type == models.ContentPartImage {
					images++
				}
			}
		}
	}
	if images != 1 {
		t.Fatalf("the screenshot's result shows %d pictures, want 1", images)
	}
	// Before any screenshot, the start screen keeps its picture.
	first := screenView(host.Requests[0].Entries)
	if first == nil || first.Content[len(first.Content)-1].Type != models.ContentPartImage {
		t.Fatalf("first request's start screen %+v; want its picture", first)
	}
}
