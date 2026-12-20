// Package computer defines openseal.computer, the bundled skill whose actions
// run on a person's own computer through the bridge
// (pkg/computer/bridge). The host binds it per run, only for an Agent run
// whose acting person owns a computer, and queues each call for that
// computer's bridge.
package computer

import (
	"fmt"
	"time"

	"github.com/axiom-studio/openseal/pkg/capability"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/skill"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Any change to an action's text, schema or risk must bump SkillVersion:
// bundled definitions are immutable per version. The machine operations'
// text and schemas come from pkg/workspace, so a change there is one too.
const (
	SkillID      = "openseal.computer"
	SkillVersion = "3.2.1"

	// ListComputers is the only computer-only action; the host answers it.
	ListComputers = "list_computers"

	// The machine operations, the same as a chat's secure VM offers
	// (pkg/workspace machine.go). The bridge runs them.
	ListDirectory = workspace.OpListDirectory
	ReadFile      = workspace.OpReadFile
	SearchFiles   = workspace.OpSearchFiles
	WriteFile     = workspace.OpWriteFile
	EditFile      = workspace.OpEditFile
	DeleteFile    = workspace.OpDeleteFile
	MoveFile      = workspace.OpMoveFile
	RunCommand    = workspace.OpRunCommand

	// The desktop operations see and drive the computer's screen
	// (pkg/workspace desktop.go). The bridge runs them; only a computer
	// offers them.
	Screenshot = workspace.OpScreenshot
	Click      = workspace.OpClick
	Move       = workspace.OpMove
	Drag       = workspace.OpDrag
	Scroll     = workspace.OpScroll
	Type       = workspace.OpType
	Key        = workspace.OpKey
	// Launch opens an installed app by its name.
	Launch = workspace.OpLaunch
	// Act runs several input steps in order in one call.
	Act = workspace.OpAct

	// Present hands files from the computer into the chat. It is no machine
	// operation (a chat's files are already in the chat); the bridge runs it
	// as bridge.OpPresent.
	Present = bridge.OpPresent

	// ComputerArgument names the computer in every action's input.
	ComputerArgument = "computer"

	// ScreenGroup is the supersession group of every action whose result
	// carries a picture of the screen.
	ScreenGroup = "screen"

	// ScreenAtStart opens the message that shows a Run the screen of the
	// computer its steps run on as they began (remoteloop.Screen); the
	// Reflex rules name it. It is no action text.
	ScreenAtStart = "Screen at start"
)

// Actions are every action of openseal.computer.
func Actions() []string {
	actions := append(append([]string{ListComputers}, workspace.MachineOps...), Present)
	return append(actions, workspace.DesktopOps...)
}

// ScreenActions are the quick actions on a computer's screen: seeing it,
// driving its pointer and keyboard, and list_computers to name it. A
// spoken turn sent from the computer calls them itself.
func ScreenActions() []string {
	return append([]string{ListComputers}, workspace.DesktopOps...)
}

// Reads reports whether an action only reads the computer: list_computers,
// the machine reads, present, which copies files into the chat but changes
// nothing on the computer, and screenshot and wait_for, which only look
// at its screen. Every other action changes files, runs a command or drives
// the pointer and keyboard, and follows the computer's approval setting.
func Reads(action string) bool {
	return action == ListComputers || action == Present || workspace.MachineOpReads(action) || workspace.DesktopOpReads(action)
}

// Consequential reports whether action with input may do what can't be
// taken back: a command or a change to files, or a click or key the model
// marked consequential (it can't be undone or acts outside this computer), alone or as a
// step of act. Seeing the screen, moving, scrolling, typing and opening an
// app (launch) are not. A
// computer running a run's steps holds these while the person is still
// saying what they want.
func Consequential(action string, input map[string]interface{}) bool {
	if workspace.MachineOp(action) {
		return !workspace.MachineOpReads(action)
	}
	switch action {
	case workspace.OpClick, workspace.OpKey:
		marked, _ := input["consequential"].(bool)
		return marked
	case workspace.OpAct:
		steps, _ := input["steps"].([]interface{})
		for _, step := range steps {
			fields, _ := step.(map[string]interface{})
			if marked, _ := fields["consequential"].(bool); marked {
				return true
			}
		}
	}
	return false
}

// BridgeOp reports whether the bridge runs action: every action but
// list_computers, which the host answers.
func BridgeOp(action string) bool {
	return action == Present || workspace.MachineOp(action) || workspace.DesktopOp(action)
}

// LoopOp reports whether a computer running a run's steps itself runs
// action there: the machine operations, checked against the folders the
// person allowed as a bridge call's are, and the desktop operations.
// present uploads to a call the host queued and list_computers is the
// host's, so both go back to the host.
func LoopOp(action string) bool {
	return workspace.MachineOp(action) || workspace.DesktopOp(action)
}

const (
	// An action's timeout is its op's timeout plus DeadlineSlack twice: once
	// for the deadline the host waits until, once more so the host's own
	// expiry, with its readable timeout error, always comes before the
	// kernel's.
	//
	// RunCommandTimeout covers the longest command.
	RunCommandTimeout = workspace.ChatCommandSeconds*time.Second + 2*DeadlineSlack
	// FileOpTimeout is how long the bridge has for a file action, and
	// FileTimeout the action's whole timeout.
	FileOpTimeout = 30 * time.Second
	FileTimeout   = FileOpTimeout + 2*DeadlineSlack
	// PresentOpTimeout is how long the bridge has to send a present call's
	// files: ten of bridge.MaxPresentBytes at a few megabits a second.
	PresentOpTimeout = 10 * time.Minute
	// DesktopOpTimeout is how long the bridge has for a desktop action: the
	// first one may wait for the person to allow screen sharing or remote
	// control.
	DesktopOpTimeout = 60 * time.Second
	// ActStepTimeout is what each act step gets on top of its own waits:
	// time to type a long text or for the person to let a consequential
	// step go ahead.
	ActStepTimeout = 3 * time.Second
	// ListComputersTimeout bounds list_computers, which the host answers.
	ListComputersTimeout = 30 * time.Second
	// DeadlineSlack is added to an op's own timeout to get the deadline the
	// host waits for a result until.
	DeadlineSlack = 30 * time.Second
)

// OpTimeout is an op's fixed time budget: run_command's longest command,
// and 0 for act, whose budget follows its steps (CallTimeout).
func OpTimeout(op string) time.Duration {
	switch op {
	case RunCommand:
		return workspace.ChatCommandSeconds * time.Second
	case Present:
		return PresentOpTimeout
	case Act:
		return 0
	}
	if workspace.DesktopOp(op) {
		return DesktopOpTimeout
	}
	return FileOpTimeout
}

// CallTimeout is how long the bridge has for one call of op with these
// arguments: a command's own timeoutSeconds, act's steps, else OpTimeout.
func CallTimeout(op string, arguments map[string]interface{}) time.Duration {
	switch op {
	case RunCommand:
		seconds := workspace.DefaultCommandSeconds
		if value, ok := arguments["timeoutSeconds"].(float64); ok && value > 0 {
			seconds = min(int(value), workspace.ChatCommandSeconds)
		}
		return time.Duration(seconds) * time.Second
	case Act:
		return actTimeout(arguments)
	}
	return OpTimeout(op)
}

// actTimeout is act's budget: DesktopOpTimeout, since the first step may
// wait for the person to allow screen sharing or remote control, plus for
// each step ActStepTimeout and its own wait (wait's ms, wait_for's
// timeoutMs as the bridge bounds them), and expect's wait when it has one.
func actTimeout(arguments map[string]interface{}) time.Duration {
	timeout := DesktopOpTimeout
	steps, _ := arguments["steps"].([]interface{})
	for _, raw := range steps {
		step, _ := raw.(map[string]interface{})
		timeout += ActStepTimeout
		op, _ := step["op"].(string)
		switch op {
		case workspace.OpWait:
			timeout += milliseconds(step["ms"], 0, workspace.MaximumWaitMs)
		case workspace.OpWaitFor:
			timeout += milliseconds(step["timeoutMs"], workspace.DefaultWaitForMs, workspace.MaximumWaitForMs)
		}
	}
	if expect, _ := arguments["expect"].([]interface{}); len(expect) > 0 {
		timeout += milliseconds(arguments["expectTimeoutMs"], workspace.DefaultExpectMs, workspace.MaximumWaitForMs)
	}
	return timeout
}

// ShortenWaits is act's input with each fixed wait step at most
// workspace.LoopWaitMs, for a computer that runs a Run's steps itself;
// any other action's input is returned as it is.
func ShortenWaits(action string, input map[string]interface{}) map[string]interface{} {
	steps, _ := input["steps"].([]interface{})
	if action != Act || len(steps) == 0 {
		return input
	}
	out := make(map[string]interface{}, len(input))
	for name, value := range input {
		out[name] = value
	}
	shortened := make([]interface{}, len(steps))
	for i, raw := range steps {
		shortened[i] = raw
		step, _ := raw.(map[string]interface{})
		if op, _ := step["op"].(string); op != workspace.OpWait {
			continue
		}
		if ms, ok := step["ms"].(float64); ok && ms > workspace.LoopWaitMs {
			short := make(map[string]interface{}, len(step))
			for name, value := range step {
				short[name] = value
			}
			short["ms"] = float64(workspace.LoopWaitMs)
			shortened[i] = short
		}
	}
	out["steps"] = shortened
	return out
}

// milliseconds is a step's wait in JSON-decoded arguments, fallback when
// left out, at most maximum.
func milliseconds(value interface{}, fallback, maximum int) time.Duration {
	ms := fallback
	if number, ok := value.(float64); ok && number > 0 {
		ms = min(int(number), maximum)
	}
	return time.Duration(ms) * time.Millisecond
}

// Folder is one folder the person allowed on a computer.
type Folder = bridge.Folder

// ListComputersInput is list_computers' input; it takes nothing.
type ListComputersInput struct{}

type ListComputersOutput struct {
	Computers []ComputerInfo `json:"computers"`
}

// ComputerInfo is one of the person's computers as the model sees it.
type ComputerInfo struct {
	Name       string     `json:"name"`
	OS         string     `json:"os"`
	Online     bool       `json:"online"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	Folders    []Folder   `json:"folders"`
	IsDefault  bool       `json:"isDefault"`
	// InUse marks the computer the person is talking from now: the one
	// whose app sent the message the Run answers.
	InUse bool `json:"inUse,omitempty"`
}

func object(required []interface{}, properties map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
}

func stringProperty() map[string]interface{} { return map[string]interface{}{"type": "string"} }

func booleanProperty() map[string]interface{} { return map[string]interface{}{"type": "boolean"} }

func computerProperty() map[string]interface{} {
	return map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 128,
		"description": "Leave out for the computer the person is talking from; else its name (run context or list_computers), needed for changes when they have several."}
}

// artifactRefs is the files present copied into the chat, with their chat
// paths, so an answer that links a path attaches that file.
func artifactRefs() map[string]interface{} {
	return map[string]interface{}{"type": "array", "minItems": 1, "items": object([]interface{}{"id", "version"}, map[string]interface{}{
		"id": stringProperty(), "version": map[string]interface{}{"type": "integer", "minimum": 1},
		// The chat path the file now has, for handing it over by path.
		"path": stringProperty(),
	})}
}

func presentAction() skill.Action {
	return skill.Action{
		Name: Present,
		Description: "Bring a file from the person's own computer into this chat: a PDF, image, deck, spreadsheet or any other file. " +
			"It copies each file into the chat's files under computers/<computer>/ and returns artifactRefs with that chat path; " +
			"link the path in your answer to show the file. Use it instead of reading a file " +
			"that is not text, or re-creating it on the secure VM. Paths are full paths on that computer inside its allowed folders, " +
			fmt.Sprintf("at most %d files of %d MB each.", bridge.MaxPresentFiles, bridge.MaxPresentBytes>>20),
		InputSchema: object([]interface{}{"paths"}, map[string]interface{}{
			ComputerArgument: computerProperty(),
			"paths": map[string]interface{}{"type": "array", "minItems": 1, "maxItems": bridge.MaxPresentFiles, "uniqueItems": true,
				"items": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": workspace.MaximumPathBytes,
					"description": "A file on the computer, such as ~/Documents/report.pdf."}},
		}),
		OutputSchema: object([]interface{}{"artifactRefs"}, map[string]interface{}{"artifactRefs": artifactRefs()}),
		SideEffect:   skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
		Timeout: capability.Duration(PresentOpTimeout + 2*DeadlineSlack), Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
	}
}

func folderSchema() map[string]interface{} {
	return object([]interface{}{"path", "access"}, map[string]interface{}{
		"path":   stringProperty(),
		"access": map[string]interface{}{"type": "string", "enum": []interface{}{bridge.AccessRead, bridge.AccessWrite}},
	})
}

// SkillDefinition is the immutable contract of openseal.computer: the
// machine and desktop operations as workspace.ComputerTarget offers them,
// list_computers and present.
func SkillDefinition() *skill.Definition {
	actions := map[string]skill.Action{
		ListComputers: {
			Name:        ListComputers,
			Description: "List the person's own connected computers, with whether each is online, the folders it allows (read or write), which is their default and which one they are using now (inUse). Use it when the person asks for something on their computer and you need its name or folders. \"My computer\" means the one in use; never pick an offline one.",
			InputSchema: object([]interface{}{}, map[string]interface{}{}),
			OutputSchema: object([]interface{}{"computers"}, map[string]interface{}{
				"computers": map[string]interface{}{"type": "array", "items": object([]interface{}{"name", "os", "online", "folders", "isDefault"}, map[string]interface{}{
					"name": stringProperty(), "os": stringProperty(), "online": booleanProperty(),
					"lastSeenAt": map[string]interface{}{"type": "string", "format": "date-time"},
					"folders":    map[string]interface{}{"type": "array", "items": folderSchema()},
					"isDefault":  booleanProperty(),
					"inUse":      booleanProperty(),
				})},
			}),
			SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
			Timeout: capability.Duration(ListComputersTimeout), Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
		},
		Present: presentAction(),
	}
	target := workspace.ComputerTarget(ComputerArgument, computerProperty())
	operations := append(workspace.MachineOperations(target), workspace.DesktopOperations(target)...)
	for _, operation := range operations {
		action := skill.Action{
			Name: operation.Op, Description: operation.Description, InputSchema: operation.InputSchema, OutputSchema: operation.OutputSchema,
			SideEffect: skill.SideEffectRead, Risk: skill.RiskLevelRead, Idempotency: skill.IdempotencySupported,
			Retry: skill.ActionRetryPolicy{MaxAttempts: 1},
		}
		// act has no fixed budget: the host's deadline for each call
		// follows its steps (CallTimeout) and ends it with a readable
		// error, so the kernel sets none of its own.
		if timeout := OpTimeout(operation.Op); timeout > 0 {
			action.Timeout = capability.Duration(timeout + 2*DeadlineSlack)
		}
		if !operation.Reads {
			action.SideEffect, action.Risk, action.Idempotency = skill.SideEffectWrite, skill.RiskLevelWrite, skill.IdempotencyRequired
		}
		// The same change again is a next step, as on the secure VM: a
		// second click on the same spot is no duplicate.
		action.Repeatable = operation.Repeatable
		// Only the newest full picture of a display stays an image in the
		// model's view, whether a screenshot or an input action took it;
		// older ones become a one-line note. Coordinates are in the newest
		// one anyway, and each picture is most of a step's input. An input
		// action's result keeps what it did; only its picture goes. The
		// view is part of the key: a zoomed region replaces only the zoom
		// before it, so the full picture coordinates refer to stays.
		keys := []string{"display", "view"}
		switch {
		case operation.Op == Screenshot:
			action.Supersedes = &skill.ResultSupersession{KeyFields: keys, Group: ScreenGroup}
		case workspace.DesktopOp(operation.Op) && workspace.DesktopOpShowsAfter(operation.Op):
			action.Supersedes = &skill.ResultSupersession{KeyFields: keys, Group: ScreenGroup, ImagesOnly: true}
		}
		actions[operation.Op] = action
	}
	// Working on the person's computer is a quick sequence they watch: once
	// a Run calls any of these, its later steps stay on the fastest tier.
	// Marking only some would flip tiers between steps, and each tier has
	// its own prompt cache.
	for name, action := range actions {
		action.LatencySensitive = true
		actions[name] = action
	}
	return &skill.Definition{
		ID: SkillID, Version: SkillVersion, Name: "Computers",
		Description: "Work on your own computer like on the secure VM: list, read, search, write, edit, delete and move files and run commands, in the folders you allow, through the bridge, show its files in the chat, see and use its screen with the pointer and keyboard, and open its apps.",
		Icon:        "computer", Category: "integrations", Tags: []string{"computer", "laptop", "desktop", "terminal", "shell", "files", "local", "screen", "mouse", "keyboard"},
		Transport: skill.TransportReference{Kind: "tool", Endpoint: SkillID},
		Actions:   actions,
	}
}
