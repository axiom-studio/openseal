package workspace

import (
	"fmt"
	"strings"

	"github.com/axiom-studio/openseal/pkg/capability"
)

// The desktop operations see and drive a person's own computer: its screen,
// pointer and keyboard. Only a computer offers them (the openseal.computer
// skill, through the bridge); a chat's secure VM has no screen. Like the
// machine operations they are defined once here: names, inputs, results.
//
// Coordinates are in the pixels of the last full screenshot (of a whole
// display, at the size input actions answer with): click, move, drag,
// scroll, act's steps and a screenshot's region take x and y in that
// picture. A region screenshot is a zoom: a sharper picture that never
// becomes the space coordinates are in, so a model that zooms twice still
// clicks where the full screenshot showed. To point at a small target it
// saw in a zoom, a pointer call names the zoom's region and gives x and y
// in the zoom's pixels. The computer is seen only in pictures and driven
// only by pointer and keyboard: every action that may change the screen
// answers with a new full screenshot of it, so the model never needs a
// step of its own to look.

// Desktop operation names, carried bare by the openseal.computer actions and
// the bridge's calls.
const (
	OpScreenshot = "screenshot"
	OpClick      = "click"
	OpMove       = "move"
	OpDrag       = "drag"
	OpScroll     = "scroll"
	OpType       = "type"
	OpKey        = "key"
	// OpLaunch opens an installed app by its name.
	OpLaunch = "launch"
	// OpAct runs several input steps in order in one call.
	OpAct = "act"
	// OpWait is a step of act only: a pause between steps.
	OpWait = "wait"
	// OpWaitFor waits on the computer until a window appears or goes, or
	// the screen changes or settles, and answers with one screenshot: an
	// action of its own and a step of act.
	OpWaitFor = "wait_for"
)

// DoneArgument is the input actions' optional boolean that the call
// completes the person's request: a computer running a Run's steps ends the
// Run once every call of the response succeeded (remoteloop.Driver), with
// no further model call. Only input actions have it; a look never ends a
// Run.
const DoneArgument = "done"

// DesktopOps are the desktop operations in the order tools list them.
var DesktopOps = []string{OpScreenshot, OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpAct, OpWaitFor}

// ActStepOps are the ops an act step may have, in the order its schema
// lists them.
var ActStepOps = []string{OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpWait, OpWaitFor}

// DesktopOpReads reports whether a desktop op only looks at the screen. The
// others move the pointer or type, and change the computer.
func DesktopOpReads(op string) bool {
	return op == OpScreenshot || op == OpWaitFor
}

// DesktopOpShowsAfter reports whether op's result carries a screenshot of
// the screen after it: every op but screenshot, whose result is the
// picture itself.
func DesktopOpShowsAfter(op string) bool {
	return op != OpScreenshot
}

// DesktopOp reports whether op is a desktop operation.
func DesktopOp(op string) bool {
	for _, known := range DesktopOps {
		if op == known {
			return true
		}
	}
	return false
}

// Limits of the desktop operations.
const (
	// DefaultScreenshotWidth and DefaultScreenshotHeight bound a screenshot
	// when the call names no size; MinimumScreenshotEdge and
	// MaximumScreenshotEdge bound the size a call may ask for. 1024 wide
	// keeps a laptop's interface text legible to the model (it reads text
	// a few pixels tall) while the picture is a third smaller than at
	// 1280: most of a screenshot's time is sending it to the host. The
	// height bound only limits a portrait screen.
	DefaultScreenshotWidth  = 1024
	DefaultScreenshotHeight = 1024
	MinimumScreenshotEdge   = 64
	MaximumScreenshotEdge   = 4096
	// MaximumScreenshotBytes bounds the encoded picture, so its result
	// (base64) stays under the host's 1 MB request limit.
	MaximumScreenshotBytes = 640 << 10
	// MaximumDisplays bounds display.
	MaximumDisplays = 16
	// MaximumClicks bounds click's clicks (a triple click selects a line).
	MaximumClicks = 3
	// DefaultScrollAmount and MaximumScrollAmount bound scroll's amount, in
	// wheel notches.
	DefaultScrollAmount = 3
	MaximumScrollAmount = 50
	// MaximumTypeText bounds type's text; MaximumKeyRepeat key's repeat.
	MaximumTypeText  = 5000
	MaximumKeyRepeat = 50
	// MaximumAppName bounds launch's app.
	MaximumAppName = 200
	// LoopWaitMs bounds an act wait step on a computer that runs a Run's
	// steps itself, where each step's time is the person's: a planned
	// wait (800 ms after a shortcut, say) mostly waits for nothing, and
	// wait_for waits for what the step should show instead.
	LoopWaitMs = 300
	// MaximumWaitMs bounds an act wait step. act itself takes any number
	// of steps; its call's timeout grows with them.
	MaximumWaitMs = 5000
	// DefaultWaitForMs and MaximumWaitForMs bound a wait_for step's
	// timeoutMs. A screen change or window that hasn't come in 2 s mostly
	// isn't coming: the model is better told than kept waiting.
	DefaultWaitForMs = 2000
	MaximumWaitForMs = 15000
)

// wait_for's until without a window: the screen changing and then
// holding still, or only holding still.
const (
	UntilChange = "change"
	UntilSettle = "settle"
)

// Screenshot views: the whole display, whose pixels coordinates are in,
// or a zoomed region of it.
const (
	ViewFull = "full"
	ViewZoom = "zoom"
)

// Screenshot formats.
const (
	FormatPNG  = "png"
	FormatJPEG = "jpeg"
)

// Pointer buttons.
const (
	ButtonLeft   = "left"
	ButtonRight  = "right"
	ButtonMiddle = "middle"
)

// Scroll directions.
const (
	ScrollUp    = "up"
	ScrollDown  = "down"
	ScrollLeft  = "left"
	ScrollRight = "right"
)

// Modifiers are the modifier keys click takes and key combines; cmd is
// Command on macOS and the Windows/Super key elsewhere.
var Modifiers = []string{"ctrl", "shift", "alt", "cmd"}

// NamedKeys are the keys key takes by name, besides single characters and
// Modifiers.
var NamedKeys = []string{
	"enter", "tab", "escape", "backspace", "delete", "space", "insert",
	"up", "down", "left", "right", "home", "end", "pageup", "pagedown",
	"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12",
	"capslock", "printscreen",
}

// Region is a rectangle in the full screenshot's pixels.
type Region struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ScreenshotInput is screenshot's input: a zoom, so Region is required
// there. Display is only for the computer's own full captures.
type ScreenshotInput struct {
	Display   *int    `json:"display,omitempty"`
	Region    *Region `json:"region,omitempty"`
	MaxWidth  int     `json:"maxWidth,omitempty"`
	MaxHeight int     `json:"maxHeight,omitempty"`
	Format    string  `json:"format,omitempty"`
}

// PointerInput is the input of click, move, drag and scroll: a point in the
// last full screenshot's pixels (in a zoom's when Region names it), and what
// to do there.
type PointerInput struct {
	X         *int     `json:"x,omitempty"`
	Y         *int     `json:"y,omitempty"`
	Region    *Region  `json:"region,omitempty"`
	ToX       int      `json:"toX"`
	ToY       int      `json:"toY"`
	Button    string   `json:"button,omitempty"`
	Clicks    int      `json:"clicks,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
	Direction string   `json:"direction,omitempty"`
	Amount    int      `json:"amount,omitempty"`
	// Consequential is click's only: see consequentialProperty.
	Consequential bool `json:"consequential,omitempty"`
}

// TypeInput is type's input.
type TypeInput struct {
	Text string `json:"text"`
}

// KeyInput is key's input: a key or combination such as ctrl+c.
type KeyInput struct {
	Keys          string `json:"keys"`
	Repeat        int    `json:"repeat,omitempty"`
	Consequential bool   `json:"consequential,omitempty"`
}

// LaunchInput is launch's input: the app, by its name.
type LaunchInput struct {
	App string `json:"app"`
}

// ActStep is one step of act: Op and the arguments of the action of that
// op (Ms for a wait).
type ActStep struct {
	Op            string   `json:"op"`
	X             *int     `json:"x,omitempty"`
	Y             *int     `json:"y,omitempty"`
	Region        *Region  `json:"region,omitempty"`
	ToX           int      `json:"toX"`
	ToY           int      `json:"toY"`
	Button        string   `json:"button,omitempty"`
	Clicks        int      `json:"clicks,omitempty"`
	Modifiers     []string `json:"modifiers,omitempty"`
	Direction     string   `json:"direction,omitempty"`
	Amount        int      `json:"amount,omitempty"`
	Text          string   `json:"text,omitempty"`
	Keys          string   `json:"keys,omitempty"`
	Repeat        int      `json:"repeat,omitempty"`
	Consequential bool     `json:"consequential,omitempty"`
	// App is launch's.
	App string `json:"app,omitempty"`
	Ms  int    `json:"ms,omitempty"`
	// Gone, Window, Until and TimeoutMs are wait_for's.
	Gone      bool   `json:"gone,omitempty"`
	Window    string `json:"window,omitempty"`
	Until     string `json:"until,omitempty"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

// Pointer is the step as click, move, drag or scroll take it.
func (s ActStep) Pointer() PointerInput {
	return PointerInput{X: s.X, Y: s.Y, Region: s.Region, ToX: s.ToX, ToY: s.ToY, Button: s.Button, Clicks: s.Clicks, Modifiers: s.Modifiers,
		Direction: s.Direction, Amount: s.Amount, Consequential: s.Consequential}
}

// Typing is the step as type takes it.
func (s ActStep) Typing() TypeInput { return TypeInput{Text: s.Text} }

// Press is the step as key takes it.
func (s ActStep) Press() KeyInput {
	return KeyInput{Keys: s.Keys, Repeat: s.Repeat, Consequential: s.Consequential}
}

// WaitForInput is wait_for's input: a window by its title or app (Window)
// to appear or, with Gone, to go; without it, the screen to change and
// settle (Until change, the default) or only to settle.
type WaitForInput struct {
	Window    string `json:"window,omitempty"`
	Gone      bool   `json:"gone,omitempty"`
	Until     string `json:"until,omitempty"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

// Step is the wait as act's wait_for step.
func (in WaitForInput) Step() ActStep {
	return ActStep{Op: OpWaitFor, Window: in.Window, Gone: in.Gone, Until: in.Until, TimeoutMs: in.TimeoutMs}
}

// MaximumWindowText bounds wait_for's window.
const MaximumWindowText = 200

// ActInput is act's input: the steps, and what the screen shows once they
// worked (Expect), which the computer checks itself so that a plan and
// finish in one response need no second look by the model.
type ActInput struct {
	// App names the app the steps are in, as launch names one: act focuses
	// it (opening it when it has no window) before the first step, and
	// every step and the end need it still focused, so keys typed into
	// whatever was in front never pass for the steps.
	App    string        `json:"app,omitempty"`
	Steps  []ActStep     `json:"steps"`
	Expect []Expectation `json:"expect,omitempty"`
	// ExpectTimeoutMs is how long the conditions may take to hold after
	// the last step.
	ExpectTimeoutMs int `json:"expectTimeoutMs,omitempty"`
	// Done is DoneArgument: an act that completes the request needs App,
	// so its end is checked in that app.
	Done bool `json:"done,omitempty"`
}

// Expectation is one condition act checks after its steps, from what the
// computer sees without the model: its list of windows, or a region of the
// last full screenshot compared with how it looked before the first step.
// It names a window, a changed region, an unchanged one or several of
// them; each must hold.
type Expectation struct {
	// Window is part of the focused window's title or app; with Open,
	// of any open window's; with Gone, of none.
	Window string `json:"window,omitempty"`
	Open   bool   `json:"open,omitempty"`
	Gone   bool   `json:"gone,omitempty"`
	// Changed is a region that looks different from before the steps
	// inside the focused window (a video playing in another app is no
	// change), Unchanged one that looks the same.
	Changed   *Region `json:"changed,omitempty"`
	Unchanged *Region `json:"unchanged,omitempty"`
}

// DefaultExpectMs and MaximumExpectations bound act's expect.
const (
	DefaultExpectMs     = 2000
	MaximumExpectations = 8
)

// Display is one of the computer's screens.
type Display struct {
	Index   int  `json:"index"`
	Width   int  `json:"width"`
	Height  int  `json:"height"`
	Primary bool `json:"primary"`
}

// ScreenshotResult answers screenshot. ModelMedia is the picture, in the
// kernel's modelMedia shape: the run loop turns it into an image the model
// sees, not text it reads. Width and Height are its pixels and Scale how
// many screen points one of its pixels covers. View is ViewFull for a
// whole display, whose pixels are the space every later x and y is in, or
// ViewZoom for a region, which is not: Region is
// then the part of the full screenshot it shows, in that screenshot's
// pixels, and what a pointer call names to give x and y in the zoom's.
type ScreenshotResult struct {
	ModelMedia ModelMedia `json:"modelMedia"`
	Width      int        `json:"width"`
	Height     int        `json:"height"`
	Scale      float64    `json:"scale"`
	Display    int        `json:"display"`
	Displays   []Display  `json:"displays"`
	View       string     `json:"view"`
	Region     *Region    `json:"region,omitempty"`
	Note       string     `json:"note"`
	// Progress is capability.ResultProgressNone when the screenshot shows
	// nothing new: the screen as the run last saw it, or a closer look at
	// part of it.
	Progress string `json:"progress,omitempty"`
}

// ModelMedia is an image an action result hands the model: the output's
// modelMedia field, which the run loop splits off the result and shows the
// model as an image.
type ModelMedia struct {
	MediaType     string `json:"mediaType"`
	ContentBase64 string `json:"contentBase64"`
}

// DesktopActionResult answers click, move, drag, scroll, type, key, launch,
// act and wait_for: the screenshot after it (ScreenshotResult's fields), or
// why it could not be taken.
type DesktopActionResult struct {
	Success bool `json:"success"`
	// Steps is how many steps act did: all of them, since it fails at the
	// first that fails.
	Steps int `json:"steps,omitempty"`
	// Expected is true when act had an expect and every condition held.
	// One that did not hold makes Success false, and Error names it.
	Expected bool `json:"expected,omitempty"`
	// Outcome is act's one line on success: every step done, expect held,
	// and the request done when the call set done.
	Outcome string `json:"outcome,omitempty"`
	// Error is why act stopped early: the step that failed and how many
	// were done. Success is then false, and the screenshot shows where it
	// stopped.
	Error string `json:"error,omitempty"`
	// Launched is the app launch opened, as the computer names it, such
	// as kitty (Terminal emulator).
	Launched string `json:"launched,omitempty"`
	// WaitedMs is how long wait_for waited; Success false with Error when
	// what it waited for did not happen in time.
	WaitedMs int `json:"waitedMs,omitempty"`
	*ScreenshotResult
	ScreenshotError string `json:"screenshotError,omitempty"`
	// ScreenNote is ScreenUnchanged when the screen after the action
	// looks as in the last picture this run was shown; no picture is sent
	// then, and that last picture still shows the screen.
	ScreenNote string `json:"screenNote,omitempty"`
	// Progress is capability.ResultProgressNone when the screen did not
	// change, and capability.ResultProgressMoved when the action only
	// scrolled it. It is this result's own, never the screenshot's.
	Progress string `json:"progress,omitempty"`
}

// ScreenUnchanged is an input action's ScreenNote when the screen looks
// as before: for a click, it had no visible effect.
const ScreenUnchanged = "The screen did not change."

// ScreenshotNeedsRegion refuses a screenshot without a region.
const ScreenshotNeedsRegion = "screenshot only zooms: give a region of the last full screenshot. The full screen comes with every action and at the start."

// DesktopOperations are the desktop operations a computer offers, in
// DesktopOps order; target's Arguments (the computer argument) are added to
// every input.
func DesktopOperations(target MachineTarget) []MachineOperation {
	operations := make([]MachineOperation, 0, len(DesktopOps))
	for _, op := range DesktopOps {
		input := desktopInput(op)
		properties := input["properties"].(map[string]interface{})
		for name, property := range target.Arguments {
			properties[name] = property
		}
		operations = append(operations, MachineOperation{
			Op: op, Reads: DesktopOpReads(op), Repeatable: !DesktopOpReads(op),
			Description:  desktopPreamble + desktopDescription(op) + description(DesktopOpShowsAfter(op) && op != OpWaitFor, afterSentence),
			InputSchema:  input,
			OutputSchema: desktopOutputSchema(op),
		})
	}
	return operations
}

// desktopPreamble starts every desktop operation's description: only a
// person's own computer has a screen, so the secure VM's rule
// (ComputerPreamble) has nothing to tell apart here.
const desktopPreamble = "On the person's own computer. "

// consequentialProperty is click's and key's consequential: the model marks
// the step that can't be undone or acts outside this computer, and the
// computer gives the person a moment to stop it. Type has none: typing alone submits nothing;
// the enter or click that follows does.
func consequentialProperty() map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "default": false,
		"description": "true only if it can't be undone or acts outside this computer (send, pay, submit a form, delete files, install): the person gets seconds to cancel. Not for edits the app can undo."}
}

// doneProperty is every input action's done (DoneArgument).
func doneProperty() map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "description": "true when this call completes the person's request; when the person's computer runs the steps, the run ends once it succeeds, with no further look."}
}

const pointSentence = "x and y are pixels of the last full screenshot, or of a zoom when you also pass that zoom's region. "

// ReadingRule is how a model reads what is on a screen, in the prompts of
// Runs that use a computer: every action already answers with the screen,
// and zooming into strip after strip of a chat took a Run dozens of steps.
const ReadingRule = "Every action on the screen returns a screenshot after it, so take no screenshot just to look. Read text in those pictures and scroll for more; zoom into a region only to check a small detail."

// afterSentence ends every input action's description.
const afterSentence = " Returns a full screenshot after it (later x and y are in its pixels), or, when the screen looks as in your last picture, screenNote \"" + ScreenUnchanged + "\" and no picture."

// description is text when add is set.
func description(add bool, text string) string {
	if add {
		return text
	}
	return ""
}

func desktopDescription(op string) string {
	switch op {
	case OpScreenshot:
		return "Zoom into part of the last full screenshot (view zoom) for a sharper look at a small detail; to click what it shows, give that region and x, y read off the zoom."
	case OpClick:
		return "Click a point. " + pointSentence +
			"clicks 2 is a double click, 3 selects a line; modifiers are held while clicking."
	case OpMove:
		return "Move the pointer without clicking, such as to open a menu or tooltip on hover. " + pointSentence
	case OpDrag:
		return "Press the left button at x,y, move to toX,toY and release: drag a file, a slider or a selection. " + pointSentence
	case OpScroll:
		return "Scroll at a point: the pointer moves there and the wheel turns amount notches in direction. " + pointSentence
	case OpType:
		return "Type text into whatever has keyboard focus; click the field first. For Enter, Tab or shortcuts use key."
	case OpKey:
		return "Press a key or combination such as enter, escape, ctrl+c, cmd+space or ctrl+shift+t, joined with +. " +
			"Modifiers: ctrl, shift, alt, cmd (Command on macOS, else Windows/Super). Keys: a single character or " +
			strings.Join(NamedKeys, ", ") + "."
	case OpLaunch:
		return "Open an installed app by its name, such as kitty, Terminal, Google Chrome or Slack, or by what it is (terminal, browser) when only one app is that: one call instead of menus or commands. " +
			"An app with a window open already gets that window brought forward and focused instead, so launch also switches to an open app. When the name matches no app or several, it fails and lists the ones it could mean. " +
			"It waits briefly for the screen to change, then returns the screen; wait_for its window only when it was still opening."
	case OpAct:
		return fmt.Sprintf("Do a whole request in one call: its steps in order, much faster than a call per step. "+
			"Calls in one response run at the same time, so steps that must happen in order go in one act. "+
			"Each step has an op (click, move, drag, scroll, type, key, launch, wait or wait_for) and that action's arguments: x and y (as click takes them), text, keys, app and so on. "+
			"wait_for waits as the wait_for action does, and ends as soon as it holds; wait waits at most ms (%d, %d when the person's computer runs the steps) for the screen to hold still after the step before, so prefer wait_for or expect. "+
			"Mark consequential as click and key do. "+
			`Such as: {"app": "Google Chrome", "steps": [{"op": "key", "keys": "ctrl+t"}, {"op": "type", "text": "example.com"}, {"op": "key", "keys": "enter"}], "expect": [{"window": "Example Domain"}], "done": true}. `+
			"The steps stop at the first that fails: success false, error says which, and the screenshot shows where they stopped. "+
			"expect is what the screen shows once the steps worked, checked on the computer after the last step for up to expectTimeoutMs (default %d): "+
			"a condition names a window (the focused one; open true: any open one; gone true: none), a region of the last full screenshot that changed inside the focused window since before the first step, or one that stayed unchanged, or several of these. "+
			"All must hold; one that doesn't makes success false and error says which, with the screenshot. "+
			"app names the app the steps are in: act focuses it first (opening it if needed) and stops when the focus leaves it; done needs app.",
			MaximumWaitMs, LoopWaitMs, DefaultExpectMs)
	case OpWaitFor:
		return fmt.Sprintf("Wait on the computer, instead of taking screenshot after screenshot, until: "+
			"a window whose title or app contains window appears (gone true: until it goes); or, without window, the screen changes and then holds still (until change, the default) or just holds still (until settle). "+
			"It waits at most timeoutMs (default %d, at most %d; leave it out unless something takes longer, such as an app starting) and returns one screenshot at the end, like an input action; success false with error when it ran out of time. Use it for anything loading or finishing.",
			DefaultWaitForMs, MaximumWaitForMs)
	}
	return ""
}

func desktopInput(op string) map[string]interface{} {
	integer := func(minimum, maximum int, description string) map[string]interface{} {
		property := map[string]interface{}{"type": "integer", "minimum": minimum, "maximum": maximum}
		if description != "" {
			property["description"] = description
		}
		return property
	}
	enum := func(values ...string) map[string]interface{} {
		items := make([]interface{}, len(values))
		for i, value := range values {
			items[i] = value
		}
		return map[string]interface{}{"type": "string", "enum": items}
	}
	// The descriptions say once where x and y are (pointSentence).
	coordinate := func(string) map[string]interface{} { return integer(0, 100000, "") }
	var required []interface{}
	properties := map[string]interface{}{}
	switch op {
	case OpClick, OpMove, OpDrag, OpScroll:
		properties["region"] = regionSchema(zoomRegion)
	}
	switch op {
	case OpScreenshot:
		required = []interface{}{"region"}
		properties["region"] = regionSchema("Part of the last full screenshot, in its pixels (never a zoom's), to see sharper.")
		properties["maxWidth"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge,
			"description": fmt.Sprintf("%d when left out.", DefaultScreenshotWidth)}
		properties["maxHeight"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge}
		format := enum(FormatJPEG, FormatPNG)
		format["default"] = FormatJPEG
		format["description"] = "png only to read tiny text exactly."
		properties["format"] = format
	case OpClick:
		required = []interface{}{"x", "y"}
		properties["x"], properties["y"] = coordinate(""), coordinate("")
		button := enum(ButtonLeft, ButtonRight, ButtonMiddle)
		button["default"] = ButtonLeft
		properties["button"] = button
		properties["clicks"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumClicks, "default": 1}
		properties["modifiers"] = map[string]interface{}{"type": "array", "uniqueItems": true, "maxItems": len(Modifiers), "items": enum(Modifiers...)}
		properties["consequential"] = consequentialProperty()
	case OpMove:
		required = []interface{}{"x", "y"}
		properties["x"], properties["y"] = coordinate("Horizontal position"), coordinate("Vertical position")
	case OpDrag:
		required = []interface{}{"x", "y", "toX", "toY"}
		properties["x"], properties["y"] = coordinate("Horizontal start"), coordinate("Vertical start")
		properties["toX"], properties["toY"] = coordinate("Horizontal end"), coordinate("Vertical end")
	case OpScroll:
		required = []interface{}{"x", "y", "direction"}
		properties["x"], properties["y"] = coordinate("Horizontal position"), coordinate("Vertical position")
		properties["direction"] = enum(ScrollUp, ScrollDown, ScrollLeft, ScrollRight)
		properties["amount"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumScrollAmount, "default": DefaultScrollAmount}
	case OpType:
		required = []interface{}{"text"}
		properties["text"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTypeText}
	case OpKey:
		required = []interface{}{"keys"}
		properties["keys"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64, "pattern": `^[^+\s]+(\+[^+\s]+)*$|^\+$`}
		properties["repeat"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumKeyRepeat, "default": 1}
		properties["consequential"] = consequentialProperty()
	case OpLaunch:
		required = []interface{}{"app"}
		properties["app"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumAppName}
	case OpAct:
		required = []interface{}{"steps"}
		properties["app"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumAppName, "description": "The app the steps are in, as launch names it."}
		properties["steps"] = map[string]interface{}{"type": "array", "minItems": 1, "items": actStepSchema(integer, enum, coordinate)}
		properties["expect"] = map[string]interface{}{"type": "array", "maxItems": MaximumExpectations, "items": expectationSchema()}
		properties["expectTimeoutMs"] = integer(1, MaximumWaitForMs, "")
	case OpWaitFor:
		for name, property := range waitForProperties(integer, enum) {
			properties[name] = property
		}
	}
	if !DesktopOpReads(op) {
		properties[DoneArgument] = doneProperty()
	}
	schema := map[string]interface{}{"type": "object", "additionalProperties": false, "properties": properties}
	if required != nil {
		schema["required"] = required
	}
	return schema
}

// actStepSchema is one act step: an op and the arguments of its action,
// each optional here and checked by the computer.
func actStepSchema(integer func(int, int, string) map[string]interface{}, enum func(...string) map[string]interface{},
	coordinate func(string) map[string]interface{}) map[string]interface{} {
	button := enum(ButtonLeft, ButtonRight, ButtonMiddle)
	button["default"] = ButtonLeft
	properties := map[string]interface{}{
		"op":            enum(ActStepOps...),
		"x":             coordinate(""),
		"y":             coordinate(""),
		"region":        regionSchema(zoomRegion),
		"toX":           coordinate(""),
		"toY":           coordinate(""),
		"button":        button,
		"clicks":        integer(1, MaximumClicks, ""),
		"modifiers":     map[string]interface{}{"type": "array", "uniqueItems": true, "maxItems": len(Modifiers), "items": enum(Modifiers...)},
		"direction":     enum(ScrollUp, ScrollDown, ScrollLeft, ScrollRight),
		"amount":        integer(1, MaximumScrollAmount, ""),
		"text":          map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTypeText},
		"keys":          map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64},
		"repeat":        integer(1, MaximumKeyRepeat, ""),
		"app":           map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumAppName},
		"consequential": consequentialProperty(),
		"ms":            integer(1, MaximumWaitMs, ""),
	}
	for name, property := range waitForProperties(integer, enum) {
		properties[name] = property
	}
	return map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"op"}, "properties": properties}
}

// expectationSchema is one condition of act's expect.
func expectationSchema() map[string]interface{} {
	boolean := map[string]interface{}{"type": "boolean", "default": false}
	return map[string]interface{}{"type": "object", "additionalProperties": false, "properties": map[string]interface{}{
		"window":    map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumWindowText, "description": "Part of the focused window's title or app."},
		"open":      boolean,
		"gone":      boolean,
		"changed":   regionSchema("Looks different from before the first step."),
		"unchanged": regionSchema("Looks the same as before the first step."),
	}}
}

// waitForProperties are wait_for's arguments, as the action and act's
// wait_for steps take them.
func waitForProperties(integer func(int, int, string) map[string]interface{}, enum func(...string) map[string]interface{}) map[string]interface{} {
	until := enum(UntilChange, UntilSettle)
	until["default"] = UntilChange
	return map[string]interface{}{
		"window":    map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumWindowText, "description": "wait_for: part of a window's title or app."},
		"gone":      map[string]interface{}{"type": "boolean", "default": false, "description": "wait_for: until it goes."},
		"until":     until,
		"timeoutMs": integer(1, MaximumWaitForMs, ""),
	}
}

// zoomRegion describes a pointer call's region.
const zoomRegion = "Only to point at what a zoom shows: that zoom's region, copied from its result; x and y (and toX, toY) are then the zoom's pixels."

// regionSchema is a Region's schema.
func regionSchema(description string) map[string]interface{} {
	integer := func(minimum int) map[string]interface{} {
		return map[string]interface{}{"type": "integer", "minimum": minimum, "maximum": 100000}
	}
	return map[string]interface{}{"type": "object", "additionalProperties": false,
		"required":    []interface{}{"x", "y", "width", "height"},
		"properties":  map[string]interface{}{"x": integer(0), "y": integer(0), "width": integer(1), "height": integer(1)},
		"description": description}
}

func desktopOutputSchema(op string) map[string]interface{} {
	str := map[string]interface{}{"type": "string"}
	integer := map[string]interface{}{"type": "integer"}
	number := map[string]interface{}{"type": "number"}
	boolean := map[string]interface{}{"type": "boolean"}
	progress := map[string]interface{}{"type": "string", "enum": []interface{}{capability.ResultProgressNone, capability.ResultProgressMoved},
		"description": "none: this call showed or did nothing new. moved: it only scrolled the screen."}
	object := func(required []interface{}, properties map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"type": "object", "required": required, "properties": properties}
	}
	switch op {
	case OpScreenshot:
		return object([]interface{}{"modelMedia", "width", "height", "scale", "display", "displays", "view"}, map[string]interface{}{
			"modelMedia": object([]interface{}{"mediaType", "contentBase64"}, map[string]interface{}{
				"mediaType": map[string]interface{}{"type": "string", "enum": []interface{}{"image/jpeg", "image/png"}}, "contentBase64": str,
			}),
			"width": integer, "height": integer, "scale": number, "display": integer, "note": str, "progress": progress,
			"view":   map[string]interface{}{"type": "string", "enum": []interface{}{ViewFull, ViewZoom}},
			"region": object([]interface{}{"x", "y", "width", "height"}, map[string]interface{}{"x": integer, "y": integer, "width": integer, "height": integer}),
			"displays": map[string]interface{}{"type": "array", "items": object([]interface{}{"index", "width", "height", "primary"}, map[string]interface{}{
				"index": integer, "width": integer, "height": integer, "primary": boolean,
			})},
		})
	}
	// An input action's result: success, and the screenshot after it.
	properties := map[string]interface{}{"success": boolean, "screenshotError": str, "screenNote": str}
	for name, property := range desktopOutputSchema(OpScreenshot)["properties"].(map[string]interface{}) {
		properties[name] = property
	}
	if op == OpAct {
		properties["steps"] = integer
		properties["expected"] = boolean
		properties["outcome"] = str
		properties["error"] = str
	}
	if op == OpLaunch {
		properties["launched"] = str
	}
	if op == OpWaitFor {
		properties["waitedMs"] = integer
		properties["error"] = str
	}
	return object([]interface{}{"success"}, properties)
}
