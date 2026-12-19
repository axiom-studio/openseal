package computer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/skill"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

func asMap(t *testing.T, value interface{}) map[string]interface{} {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestSkillDefinitionRegistersWithPolicies(t *testing.T) {
	d := SkillDefinition()
	catalog := skill.NewCatalog()
	if err := catalog.Register(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if d.ID != "openseal.computer" || d.Version != "1.11.2" || d.Name != "Computers" || d.Icon != "computer" || d.Category != "integrations" ||
		d.Transport.Kind != "tool" || d.Transport.Endpoint != SkillID || d.BindingTools != nil || len(d.Actions) != len(Actions()) || len(Actions()) != 21 {
		t.Fatalf("definition = %#v", d)
	}
	for _, name := range []string{ListComputers, ListDirectory, ReadFile, SearchFiles, Present, Screenshot, ReadScreen, workspace.OpWaitFor} {
		action := d.Actions[name]
		if !Reads(name) || action.SideEffect != skill.SideEffectRead || action.Risk != skill.RiskLevelRead || action.AlwaysReview() {
			t.Errorf("%s must be a read", name)
		}
	}
	for _, name := range []string{WriteFile, EditFile, DeleteFile, MoveFile, RunCommand, Click, Move, Drag, Scroll, Type, Key, Launch} {
		action := d.Actions[name]
		if Reads(name) || action.SideEffect != skill.SideEffectWrite || action.Risk != skill.RiskLevelWrite || action.Idempotency != skill.IdempotencyRequired || action.AlwaysReview() {
			t.Errorf("%s must be a write requiring idempotency; review comes from the host policy", name)
		}
	}
	// present sends up to ten large files; the kernel still waits past the host.
	if timeout := d.Actions[Present].Timeout.Duration(); timeout != 660*time.Second || timeout <= PresentOpTimeout+DeadlineSlack {
		t.Fatalf("present timeout = %s", timeout)
	}
	if d.Actions[RunCommand].Timeout.Duration() != 660*time.Second || !d.Actions[RunCommand].Repeatable {
		t.Fatalf("run_command = %#v", d.Actions[RunCommand])
	}
	// The host stops waiting at op timeout + DeadlineSlack; the kernel's
	// action timeout must come later so the host's timeout error wins.
	for _, name := range workspace.MachineOps {
		if timeout := d.Actions[name].Timeout.Duration(); name != RunCommand && (timeout != 90*time.Second || timeout <= FileOpTimeout+DeadlineSlack) {
			t.Errorf("%s timeout = %s", name, timeout)
		}
	}
	for _, name := range workspace.DesktopOps {
		if name == Act {
			continue
		}
		if timeout := d.Actions[name].Timeout.Duration(); timeout != 120*time.Second || timeout <= DesktopOpTimeout+DeadlineSlack {
			t.Errorf("%s timeout = %s", name, timeout)
		}
		if !workspace.DesktopOpReads(name) && !d.Actions[name].Repeatable {
			t.Errorf("%s must be repeatable: the same click again is a next step", name)
		}
	}
	for name, action := range d.Actions {
		if action.Retry.MaxAttempts != 1 || action.InputSchema["additionalProperties"] != false || (action.Timeout <= 0) != (name == Act) {
			t.Errorf("%s must have a closed input, a timeout and no automatic retry", name)
		}
	}
}

// The computer's actions are the secure VM's machine operations: the same
// arguments, plus computer, minus chat.
func TestActionsAreTheSecureVMsOperations(t *testing.T) {
	d := SkillDefinition()
	chat := map[string]workspace.Operation{}
	for _, operation := range workspace.Operations(workspace.ChatAuthority("c")) {
		chat[strings.TrimPrefix(operation.Name, workspace.OperationPrefix)] = operation
	}
	for _, op := range workspace.MachineOps {
		action, ok := d.Actions[op]
		if !ok {
			t.Fatalf("missing %s", op)
		}
		if !strings.HasPrefix(action.Description, workspace.ComputerPreamble) {
			t.Errorf("%s must say it acts on the person's computer: %q", op, action.Description)
		}
		mine := action.InputSchema["properties"].(map[string]interface{})
		theirs := chat[op].InputSchema["properties"].(map[string]interface{})
		if _, ok := mine[ComputerArgument]; !ok {
			t.Errorf("%s has no computer argument", op)
		}
		for name := range theirs {
			if _, ok := mine[name]; !ok && name != workspace.ChatArgument {
				t.Errorf("%s lacks the secure VM's %s", op, name)
			}
		}
		for name := range mine {
			if _, ok := theirs[name]; !ok && name != ComputerArgument {
				t.Errorf("%s has %s, which the secure VM lacks", op, name)
			}
		}
		if fmt.Sprint(action.InputSchema["required"]) != fmt.Sprint(chat[op].InputSchema["required"]) {
			t.Errorf("%s requires %v, the secure VM %v", op, action.InputSchema["required"], chat[op].InputSchema["required"])
		}
	}
}

func TestInputsAndOutputsMatchSchemas(t *testing.T) {
	d := SkillDefinition()
	catalog := skill.NewCatalog()
	if err := catalog.Register(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	source := skill.DefinitionSourceIdentity(d)
	valid := map[string]map[string]interface{}{
		ListComputers: {},
		ListDirectory: {"computer": "laptop", "path": "~/code", "depth": 3},
		ReadFile:      {"path": "/home/k/notes.md", "maxBytes": 1000},
		SearchFiles:   {"query": "TODO", "path": "~/code", "glob": "*.go", "regex": false},
		WriteFile:     {"path": "~/notes.md", "content": ""},
		EditFile:      {"path": "~/notes.md", "oldText": "a", "newText": "b", "replaceAll": true},
		DeleteFile:    {"path": "~/notes.md"},
		MoveFile:      {"path": "~/a.md", "destination": "~/b.md"},
		RunCommand:    {"computer": "Studio Mac", "command": "git status", "workingDirectory": "~/code/app", "timeoutSeconds": 600},
		Present:       {"computer": "Studio Mac", "paths": []interface{}{"~/Documents/q3.pdf", "/Users/k/deck.pptx"}},
		Screenshot:    {"computer": "Studio Mac", "region": map[string]interface{}{"x": 10, "y": 20, "width": 300, "height": 200}, "maxWidth": 1024, "maxHeight": 768, "format": "png"},
		ReadScreen:    {"scope": "window", "maxNodes": 200},
		Click:         {"x": 640, "y": 400, "button": "right", "clicks": 2, "modifiers": []interface{}{"cmd", "shift"}},
		Move:          {"x": 0, "y": 0},
		Drag:          {"x": 10, "y": 10, "toX": 400, "toY": 300},
		Scroll:        {"x": 640, "y": 400, "direction": "down", "amount": 5},
		Type:          {"text": "Hello, world"},
		Key:           {"keys": "ctrl+shift+t", "repeat": 2, "screenshot": false},
		Launch:        {"app": "kitty"},
		Act: {"steps": []interface{}{
			map[string]interface{}{"op": "launch", "app": "Firefox"},
			map[string]interface{}{"op": "click", "x": 640, "y": 400},
			map[string]interface{}{"op": "type", "text": "hello"},
			map[string]interface{}{"op": "wait", "ms": 200},
			map[string]interface{}{"op": "key", "keys": "enter", "consequential": true},
			map[string]interface{}{"op": "wait_for", "target": map[string]interface{}{"text": "Sent", "role": "label"}, "timeoutMs": 8000},
			map[string]interface{}{"op": "wait_for", "target": map[string]interface{}{"text": "Sending"}, "gone": true},
			map[string]interface{}{"op": "click", "target": map[string]interface{}{"text": "Followers", "role": "link"}},
		}},
	}
	// A click names an element instead of a point.
	if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, Click, map[string]interface{}{"target": map[string]interface{}{"text": "Followers"}, "consequential": true}); err != nil {
		t.Errorf("click by target: %v", err)
	}
	for _, input := range []map[string]interface{}{
		{"target": map[string]interface{}{"role": "link"}},
		{"target": map[string]interface{}{"text": "Followers", "near": "top"}},
		{"steps": []interface{}{map[string]interface{}{"op": "wait_for", "role": "window"}}},
	} {
		action := Click
		if _, ok := input["steps"]; ok {
			action = Act
		}
		if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, action, input); err == nil {
			t.Errorf("%s accepted %#v", action, input)
		}
	}
	for action, input := range valid {
		if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, action, input); err != nil {
			t.Errorf("%s: %v", action, err)
		}
	}
	invalid := map[string]map[string]interface{}{
		RunCommand:    {"command": "sleep 1000", "timeoutSeconds": 601},
		ListDirectory: {"path": "~", "depth": 9},
		ReadFile:      {"path": "~/a", "chat": "c2"},
		WriteFile:     {"path": "~/a"},
		MoveFile:      {"path": "~/a"},
		Present:       {"paths": []interface{}{}},
		Screenshot:    {"format": "gif"},
		ReadScreen:    {"maxNodes": 5000},
		Click:         {"x": 1, "y": 1, "clicks": 4},
		Move:          {"x": -1, "y": 0},
		Drag:          {"x": 1, "y": 1},
		Scroll:        {"x": 1, "y": 1},
		Type:          {"text": ""},
		Key:           {"keys": "ctrl+ c"},
		Launch:        {"app": ""},
		Act:           {"steps": []interface{}{map[string]interface{}{"op": "open"}}},
	}
	tooMany := make([]interface{}, 11)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("~/%d.pdf", i)
	}
	for _, input := range []map[string]interface{}{{"paths": tooMany}, {"paths": []interface{}{"~/a.pdf", "~/a.pdf"}}, {"path": "~/a.pdf"}} {
		if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, Present, input); err == nil {
			t.Errorf("present accepted %#v", input)
		}
	}
	for action, input := range invalid {
		if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, action, input); err == nil {
			t.Errorf("%s accepted %#v", action, input)
		}
	}

	seen := time.Unix(1_800_000_000, 0).UTC()
	x, y := 12, 40
	outputs := map[string]interface{}{
		ListComputers: ListComputersOutput{Computers: []ComputerInfo{
			{Name: "Studio Mac", OS: "darwin", Online: true, LastSeenAt: &seen, Folders: []Folder{{Path: "~/code", Access: "write"}}, IsDefault: true},
			{Name: "Old laptop", OS: "linux", Folders: []Folder{}},
			{Name: "Desk PC", OS: "linux", Online: true, Folders: []Folder{}, InUse: true},
		}},
		ListDirectory: workspace.ListDirectoryResult{Entries: []workspace.Entry{{Path: "/Users/k/src", Type: workspace.EntryDirectory}, {Path: "/Users/k/a.md", Type: workspace.EntryFile, Size: workspace.FileSize(1), MediaType: "text/markdown"}}},
		ReadFile:      workspace.ReadFileResult{Path: "/Users/k/a.md", MediaType: "text/markdown", Size: 1, Content: "x"},
		SearchFiles:   workspace.SearchFilesResult{Matches: []workspace.SearchMatch{{Path: "/Users/k/a.md", Line: 1, Text: "x"}}},
		WriteFile:     workspace.ChangeResult{Success: true, ChangedPaths: []string{"/Users/k/a.md"}},
		EditFile:      workspace.ChangeResult{Success: true, ChangedPaths: []string{"/Users/k/a.md"}, Replacements: 2},
		DeleteFile:    workspace.ChangeResult{Success: true, ChangedPaths: []string{"/Users/k/a.md"}},
		MoveFile:      workspace.ChangeResult{Success: true, ChangedPaths: []string{"/Users/k/a.md", "/Users/k/b.md"}},
		RunCommand:    workspace.CommandResult{ExitStatus: 1, Stderr: "boom", DurationMs: 12},
		Present:       map[string]interface{}{"artifactRefs": []interface{}{map[string]interface{}{"id": "file-1", "version": 1, "path": "computers/studio-mac/q3.pdf"}}},
		Screenshot: workspace.ScreenshotResult{ModelMedia: workspace.ModelMedia{MediaType: "image/jpeg", ContentBase64: "aGk="}, Width: 1280, Height: 800, Scale: 1.5, Display: 0,
			Displays: []workspace.Display{{Index: 0, Width: 1920, Height: 1200, Primary: true}}, Note: "x and y are this screenshot's pixels."},
		ReadScreen: workspace.ReadScreenResult{App: "Safari", Window: "Start", Width: 1280, Height: 800, Scale: 1.5,
			Nodes: []workspace.ScreenNode{{Depth: 0, Role: "window", Name: "Start"}, {Depth: 1, Role: "button", Name: "Back", X: &x, Y: &y, Width: 20, Height: 20, Focused: true}}},
		Click: workspace.DesktopActionResult{Success: true, ScreenshotResult: &workspace.ScreenshotResult{ModelMedia: workspace.ModelMedia{MediaType: "image/jpeg", ContentBase64: "aGk="},
			Width: 1280, Height: 800, Scale: 1.5, Displays: []workspace.Display{{Index: 0, Width: 1920, Height: 1200, Primary: true}}, Note: "x and y are this screenshot's pixels."}, Clicked: `link "Followers" at 412, 230`},
		Key:  workspace.DesktopActionResult{Success: true, ScreenNote: workspace.ScreenUnchanged},
		Type: workspace.DesktopActionResult{Success: true, ScreenshotError: "The screen did not answer in time."},
		Act:  workspace.DesktopActionResult{Success: false, Steps: 3, Error: "Step 4 of 5 (wait_for): Waited 5 s for 'Sent' and it didn't appear. Steps 1–3 were done."},
	}
	binding := &skill.Binding{ID: "computer"}
	for action, output := range outputs {
		bound := &skill.BoundAction{Definition: d, Binding: binding, Action: d.Actions[action]}
		if err := catalog.ValidateOutput(t.Context(), bound, asMap(t, output)); err != nil {
			t.Errorf("%s: %v", action, err)
		}
	}
}

// A screenshot reaches the model as an image (modelMedia), and only the
// newest full picture of a display stays one, whether a screenshot or an
// input action took it: older screenshots become a one-line note, and
// older input results keep what they did without their picture. A zoomed
// region is keyed apart, so it never hides the full picture coordinates
// refer to.
func TestScreenshotIsModelMediaSupersededByDisplayAndView(t *testing.T) {
	keyed := func(s *skill.ResultSupersession) bool {
		return s != nil && len(s.KeyFields) == 2 && s.KeyFields[0] == "display" && s.KeyFields[1] == "view"
	}
	action := SkillDefinition().Actions[Screenshot]
	if !keyed(action.Supersedes) || action.Supersedes.Group != ScreenGroup || action.Supersedes.ImagesOnly {
		t.Fatalf("screenshot supersedes = %+v, want keyed by display and view in the screen group", action.Supersedes)
	}
	output := asMap(t, workspace.ScreenshotResult{ModelMedia: workspace.ModelMedia{MediaType: "image/png", ContentBase64: "aGk="}, Width: 1, Height: 1, Scale: 1})
	media, _ := output["modelMedia"].(map[string]interface{})
	if media["mediaType"] != "image/png" || media["contentBase64"] != "aGk=" || output["data"] != nil {
		t.Fatalf("screenshot output = %v, want the picture under modelMedia", output)
	}
	for _, name := range Actions() {
		supersedes := SkillDefinition().Actions[name].Supersedes
		switch {
		case name == Screenshot:
		case workspace.DesktopOp(name) && workspace.DesktopOpShowsAfter(name):
			if !keyed(supersedes) || supersedes.Group != ScreenGroup || !supersedes.ImagesOnly {
				t.Errorf("%s supersedes = %+v, want only its picture, in the screen group", name, supersedes)
			}
		case supersedes != nil:
			t.Errorf("%s supersedes its earlier results", name)
		}
	}
}

func TestEveryActionIsLatencySensitive(t *testing.T) {
	for name, action := range SkillDefinition().Actions {
		if !action.LatencySensitive {
			t.Errorf("%s latencySensitive = %v", name, action.LatencySensitive)
		}
	}
}

func TestBridgeRunsEveryActionButListComputers(t *testing.T) {
	for _, action := range Actions() {
		if BridgeOp(action) == (action == ListComputers) {
			t.Errorf("BridgeOp(%s) = %v", action, BridgeOp(action))
		}
	}
	if BridgeOp("format_disk") {
		t.Fatal("BridgeOp accepts an unknown action")
	}
}

func TestAComputerRunsItsMachineAndScreenActionsInARunsSteps(t *testing.T) {
	for _, action := range Actions() {
		host := action == ListComputers || action == Present
		if LoopOp(action) == host {
			t.Errorf("LoopOp(%s) = %v", action, LoopOp(action))
		}
	}
	for _, action := range []string{RunCommand, WriteFile, ReadFile, Click} {
		if !LoopOp(action) {
			t.Errorf("LoopOp(%s) = false", action)
		}
	}
}

func TestComputerBindingsHoldAConnection(t *testing.T) {
	if !skill.BindingHoldsConnection(&skill.Binding{SkillID: SkillID}) {
		t.Fatalf("a %s binding must count as a connection, so Team members and connection-free activations leave it out", SkillID)
	}
}

// act takes any number of steps, and its call's timeout follows them: the
// kernel sets none, so the host's deadline, grown with the steps, decides.
func TestActIsUnboundedAndHasTimeForEveryStep(t *testing.T) {
	steps := make([]interface{}, 40)
	for i := range steps {
		steps[i] = map[string]interface{}{"op": "key", "keys": "tab"}
	}
	d := SkillDefinition()
	catalog := skill.NewCatalog()
	if err := catalog.Register(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	source := skill.DefinitionSourceIdentity(d)
	if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, Act, map[string]interface{}{"steps": steps}); err != nil {
		t.Errorf("act refused %d steps: %v", len(steps), err)
	}
	if err := catalog.ValidateDefinitionInput(t.Context(), d.ID, d.Version, source, Act, map[string]interface{}{"steps": []interface{}{}}); err == nil {
		t.Error("act accepted no steps")
	}
	if timeout := d.Actions[Act].Timeout; timeout != 0 {
		t.Errorf("act kernel timeout = %v, want none", timeout.Duration())
	}
	if got, want := CallTimeout(Act, map[string]interface{}{"steps": steps}), DesktopOpTimeout+40*ActStepTimeout; got != want {
		t.Errorf("40 key steps: timeout %v, want %v", got, want)
	}
	waits := map[string]interface{}{"steps": []interface{}{
		map[string]interface{}{"op": "wait", "ms": 2000.0},
		map[string]interface{}{"op": "wait_for", "target": map[string]interface{}{"text": "Inbox"}},
		map[string]interface{}{"op": "wait_for", "timeoutMs": 12000.0},
		map[string]interface{}{"op": "wait_for", "timeoutMs": 999999.0},
	}}
	want := DesktopOpTimeout + 4*ActStepTimeout + (2000+workspace.DefaultWaitForMs+12000+workspace.MaximumWaitForMs)*time.Millisecond
	if got := CallTimeout(Act, waits); got != want {
		t.Errorf("waits: timeout %v, want %v", got, want)
	}
	if got := CallTimeout(Act, nil); got != DesktopOpTimeout {
		t.Errorf("no steps: timeout %v, want %v", got, DesktopOpTimeout)
	}
	if Reads(Act) || !BridgeOp(Act) {
		t.Error("act drives the screen: the bridge runs it, under the approval setting")
	}
}

// A command's call gets its own timeoutSeconds, at most the longest
// command; ops whose time does not follow their arguments keep OpTimeout.
func TestCallTimeoutFollowsTheCommand(t *testing.T) {
	if got := CallTimeout(RunCommand, map[string]interface{}{"timeoutSeconds": 5.0}); got != 5*time.Second {
		t.Errorf("5 s command = %v", got)
	}
	if got := CallTimeout(RunCommand, map[string]interface{}{"timeoutSeconds": 5000.0}); got != workspace.ChatCommandSeconds*time.Second {
		t.Errorf("long command = %v", got)
	}
	if got := CallTimeout(RunCommand, nil); got != workspace.DefaultCommandSeconds*time.Second {
		t.Errorf("default command = %v", got)
	}
	if got := CallTimeout(Click, nil); got != DesktopOpTimeout {
		t.Errorf("click = %v", got)
	}
	if got := CallTimeout(Present, nil); got != PresentOpTimeout {
		t.Errorf("present = %v", got)
	}
}

func TestConsequentialHoldsOnlyWhatCantBeTakenBack(t *testing.T) {
	cases := []struct {
		action string
		input  map[string]interface{}
		want   bool
	}{
		{workspace.OpScreenshot, nil, false},
		{workspace.OpType, map[string]interface{}{"text": "hello"}, false},
		{workspace.OpClick, map[string]interface{}{"x": 1.0, "y": 2.0}, false},
		{workspace.OpClick, map[string]interface{}{"consequential": true}, true},
		{workspace.OpKey, map[string]interface{}{"keys": "enter", "consequential": true}, true},
		{workspace.OpAct, map[string]interface{}{"steps": []interface{}{map[string]interface{}{"op": "type"}, map[string]interface{}{"op": "key", "consequential": true}}}, true},
		{workspace.OpAct, map[string]interface{}{"steps": []interface{}{map[string]interface{}{"op": "type"}}}, false},
		{RunCommand, map[string]interface{}{"command": "ls"}, true},
	}
	for _, c := range cases {
		if got := Consequential(c.action, c.input); got != c.want {
			t.Errorf("Consequential(%s, %v) = %v, want %v", c.action, c.input, got, c.want)
		}
	}
}

func TestShortenWaitsCutsOnlyFixedWaitsOfAct(t *testing.T) {
	input := map[string]interface{}{"steps": []interface{}{
		map[string]interface{}{"op": "key", "keys": "ctrl+k"},
		map[string]interface{}{"op": "wait", "ms": float64(800)},
		map[string]interface{}{"op": "wait", "ms": float64(100)},
		map[string]interface{}{"op": "wait_for", "timeoutMs": float64(5000)},
	}}
	out := ShortenWaits(Act, input)
	steps := out["steps"].([]interface{})
	if steps[1].(map[string]interface{})["ms"] != float64(workspace.LoopWaitMs) || steps[2].(map[string]interface{})["ms"] != float64(100) ||
		steps[3].(map[string]interface{})["timeoutMs"] != float64(5000) {
		t.Fatalf("steps = %v", steps)
	}
	if input["steps"].([]interface{})[1].(map[string]interface{})["ms"] != float64(800) {
		t.Fatal("the model's own input changed")
	}
	if got := ShortenWaits(workspace.OpClick, map[string]interface{}{"ms": float64(800)}); got["ms"] != float64(800) {
		t.Fatalf("click = %v", got)
	}
}
