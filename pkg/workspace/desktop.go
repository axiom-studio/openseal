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
// picture, and every position a result reports (text lines, elements) is
// in it. A region screenshot, and one taken to read, is a zoom: a sharper
// picture that never becomes the space coordinates are in, so a model that
// zooms twice still clicks where the full screenshot showed. To point at
// a small target it saw in a zoom, a pointer call names the zoom's region
// and gives x and y in the zoom's pixels. A click (and act's click
// steps) may instead name an element by its text (Target), which the
// computer finds in the accessibility tree. read_screen reports where
// elements are in the same pixels, so the model can act on the tree
// without a new picture. Every input action answers with a new full
// screenshot of the screen after it, so the model sees what it did
// without a step of its own.

// Desktop operation names, carried bare by the openseal.computer actions and
// the bridge's calls.
const (
	OpScreenshot = "screenshot"
	OpReadScreen = "read_screen"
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
	// OpWaitFor waits on the computer until a text or an element appears
	// on screen or goes, a window appears or goes, or the screen changes
	// or settles, and answers with one screenshot: an action of its own
	// and a step of act.
	OpWaitFor = "wait_for"
)

// DesktopOps are the desktop operations in the order tools list them.
var DesktopOps = []string{OpScreenshot, OpReadScreen, OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpAct, OpWaitFor}

// ActStepOps are the ops an act step may have, in the order its schema
// lists them.
var ActStepOps = []string{OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpWait, OpWaitFor}

// DesktopOpReads reports whether a desktop op only looks at the screen. The
// others move the pointer or type, and change the computer.
func DesktopOpReads(op string) bool {
	return op == OpScreenshot || op == OpReadScreen || op == OpWaitFor
}

// DesktopOpShowsAfter reports whether op's result carries a screenshot of
// the screen after it: every input action but launch, which returns once
// the app started, before its window shows, and wait_for, which looks.
func DesktopOpShowsAfter(op string) bool {
	return !DesktopOpReads(op) && op != OpLaunch || op == OpWaitFor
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
	// ReadScreenshotEdge bounds the longer edge of a whole-display
	// screenshot taken to read (purpose read, or text) when the call
	// names no size: sharp enough to read a laptop's text, where a 4K
	// display's own size was ~600 KB and a second to send. A region is
	// captured at up to its full detail.
	ReadScreenshotEdge = 1600
	// MaximumScreenshotBytes bounds the encoded picture, so its result
	// (base64) stays under the host's 1 MB request limit.
	MaximumScreenshotBytes = 640 << 10
	// MaximumDisplays bounds display.
	MaximumDisplays = 16
	// DefaultScreenNodes and MaximumScreenNodes bound read_screen's
	// maxNodes; ScreenTextBytes is the most of an element's name or value it
	// returns. ScreenLineBytes bounds one line of its text and
	// ScreenTextLimit the whole text: about 4,000 tokens, a screen of a chat
	// or a page, so reading a long one is read, scroll, read again.
	DefaultScreenNodes = 500
	MaximumScreenNodes = 1000
	ScreenTextBytes    = 200
	ScreenLineBytes    = 1000
	ScreenTextLimit    = 16 << 10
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
	// timeoutMs.
	DefaultWaitForMs = 5000
	MaximumWaitForMs = 15000
)

// wait_for's until without a target or window: the screen changing and
// then holding still, or only holding still.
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

// Screenshot purposes: a picture to act on, small and quick, or one to
// read text in, at the screen's full resolution and sharper.
const (
	PurposeAct  = "act"
	PurposeRead = "read"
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

// read_screen scopes.
const (
	ScopeWindow = "window"
	ScopeScreen = "screen"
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

// ScreenshotInput is screenshot's input.
type ScreenshotInput struct {
	Display   *int    `json:"display,omitempty"`
	Region    *Region `json:"region,omitempty"`
	MaxWidth  int     `json:"maxWidth,omitempty"`
	MaxHeight int     `json:"maxHeight,omitempty"`
	Format    string  `json:"format,omitempty"`
	// Purpose is PurposeAct (the default) or PurposeRead.
	Purpose string `json:"purpose,omitempty"`
	// Text also returns the text recognized in the picture (OCR).
	Text bool `json:"text,omitempty"`
}

// Reading reports whether the screenshot is taken to read text, with
// purpose read or text: captured larger (ReadScreenshotEdge, a region at
// its full detail) unless maxWidth or maxHeight say otherwise, and
// encoded at a higher quality.
func (in ScreenshotInput) Reading() bool { return in.Purpose == PurposeRead || in.Text }

// ReadScreenInput is read_screen's input.
type ReadScreenInput struct {
	Scope    string `json:"scope,omitempty"`
	MaxNodes int    `json:"maxNodes,omitempty"`
}

// Target names an element on screen by what it says, for the computer to
// find in the accessibility tree instead of x and y: an element whose name
// or value is Text (exactly before containing it, any case) and whose role
// contains Role, when given.
type Target struct {
	Text string `json:"text"`
	Role string `json:"role,omitempty"`
}

// roleAliases are other role names the trees of macOS (AX), Windows (UI
// Automation) and Linux (AT-SPI) give the kinds of element a model names.
// A role matches when the element's role, without case or spaces,
// contains the asked role or one of its aliases.
var roleAliases = map[string][]string{
	"textbox":  {"entry", "edit", "textfield", "textarea", "searchfield", "combobox"},
	"link":     {"hyperlink"},
	"checkbox": {"checkbutton"},
	"menuitem": {"menuitem"},
	"tab":      {"pagetab", "tabitem", "radiobutton"},
	"image":    {"img", "graphic", "icon"},
}

// CompactRole folds case and drops spaces, dashes and underscores, so
// roles of different trees compare.
func CompactRole(text string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '_' || r == '-' {
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(text)))
}

// RoleMatches reports whether an element's role is the asked role (a
// Target's), or any role when none is asked.
func RoleMatches(role, asked string) bool {
	if asked == "" {
		return true
	}
	role, asked = CompactRole(role), CompactRole(asked)
	if strings.Contains(role, asked) {
		return true
	}
	for _, alias := range roleAliases[asked] {
		if strings.Contains(role, alias) {
			return true
		}
	}
	return false
}

// MaximumTargetRole bounds a Target's role.
const MaximumTargetRole = 64

// PointerInput is the input of click, move, drag and scroll: a point in the
// last full screenshot's pixels (in a zoom's when Region names it), or for
// click an element Target, and what to do there. Screenshot false, here and
// in TypeInput and KeyInput, leaves out the screenshot after it.
type PointerInput struct {
	X         *int     `json:"x,omitempty"`
	Y         *int     `json:"y,omitempty"`
	Region    *Region  `json:"region,omitempty"`
	Target    *Target  `json:"target,omitempty"`
	ToX       int      `json:"toX"`
	ToY       int      `json:"toY"`
	Button    string   `json:"button,omitempty"`
	Clicks    int      `json:"clicks,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
	Direction string   `json:"direction,omitempty"`
	Amount    int      `json:"amount,omitempty"`
	// Consequential is click's only: see consequentialProperty.
	Consequential bool  `json:"consequential,omitempty"`
	Screenshot    *bool `json:"screenshot,omitempty"`
}

// TypeInput is type's input.
type TypeInput struct {
	Text       string `json:"text"`
	Screenshot *bool  `json:"screenshot,omitempty"`
}

// KeyInput is key's input: a key or combination such as ctrl+c.
type KeyInput struct {
	Keys          string `json:"keys"`
	Repeat        int    `json:"repeat,omitempty"`
	Consequential bool   `json:"consequential,omitempty"`
	Screenshot    *bool  `json:"screenshot,omitempty"`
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
	Target        *Target  `json:"target,omitempty"`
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
	// Gone, Window, Until and TimeoutMs are wait_for's, with Target.
	Gone      bool   `json:"gone,omitempty"`
	Window    string `json:"window,omitempty"`
	Until     string `json:"until,omitempty"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

// Pointer is the step as click, move, drag or scroll take it.
func (s ActStep) Pointer() PointerInput {
	return PointerInput{X: s.X, Y: s.Y, Region: s.Region, Target: s.Target, ToX: s.ToX, ToY: s.ToY, Button: s.Button, Clicks: s.Clicks, Modifiers: s.Modifiers,
		Direction: s.Direction, Amount: s.Amount, Consequential: s.Consequential}
}

// Typing is the step as type takes it.
func (s ActStep) Typing() TypeInput { return TypeInput{Text: s.Text} }

// Press is the step as key takes it.
func (s ActStep) Press() KeyInput {
	return KeyInput{Keys: s.Keys, Repeat: s.Repeat, Consequential: s.Consequential}
}

// WaitForInput is wait_for's input: a text or element (Target), or a
// window by its title or app (Window), to appear or, with Gone, to go;
// without either, the screen to change and settle (Until change, the
// default) or only to settle.
type WaitForInput struct {
	Target    *Target `json:"target,omitempty"`
	Window    string  `json:"window,omitempty"`
	Gone      bool    `json:"gone,omitempty"`
	Until     string  `json:"until,omitempty"`
	TimeoutMs int     `json:"timeoutMs,omitempty"`
}

// Step is the wait as act's wait_for step.
func (in WaitForInput) Step() ActStep {
	return ActStep{Op: OpWaitFor, Target: in.Target, Window: in.Window, Gone: in.Gone, Until: in.Until, TimeoutMs: in.TimeoutMs}
}

// MaximumWindowText bounds wait_for's window.
const MaximumWindowText = 200

// ActInput is act's input.
type ActInput struct {
	Steps      []ActStep `json:"steps"`
	Screenshot *bool     `json:"screenshot,omitempty"`
}

// WantsScreenshot is whether an input action's caller wants the screenshot
// after it: unless it said false.
func WantsScreenshot(screenshot *bool) bool { return screenshot == nil || *screenshot }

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
// ViewZoom for a region or a picture taken to read, which is not: Region is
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
	// Lines are the text recognized in the picture, for a screenshot
	// taken with text, in reading order and at most ScreenTextLimit bytes
	// of text; TextNote says when they were cut or none were found.
	Lines    []ScreenTextLine `json:"lines,omitempty"`
	TextNote string           `json:"textNote,omitempty"`
	// Progress is capability.ResultProgressNone when the screenshot shows
	// nothing new: the screen as the run last saw it, or a closer look at
	// part of it.
	Progress string `json:"progress,omitempty"`
}

// ScreenTextLine is a line of text recognized in a screenshot. X and Y are
// its centre and Width and Height its size, in the last full screenshot's
// pixels, like a ScreenNode's.
type ScreenTextLine struct {
	Text   string `json:"text"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// ModelMedia is an image an action result hands the model: the output's
// modelMedia field, which the run loop splits off the result and shows the
// model as an image.
type ModelMedia struct {
	MediaType     string `json:"mediaType"`
	ContentBase64 string `json:"contentBase64"`
}

// ScreenNode is one element on screen. X and Y are its centre and Width and
// Height its size, in the last full screenshot's pixels; they are left out when
// the element is not in that screenshot.
type ScreenNode struct {
	Depth    int    `json:"depth"`
	Role     string `json:"role"`
	Name     string `json:"name,omitempty"`
	Value    string `json:"value,omitempty"`
	X        *int   `json:"x,omitempty"`
	Y        *int   `json:"y,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Focused  bool   `json:"focused,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// ReadScreenResult answers read_screen. Text is what the screen says, in
// reading order (the tree's): a "# " heading per window, then one line per
// element with text, ending in its centre as @x,y in the last full
// screenshot's pixels when it has one; at most ScreenTextLimit bytes. Nodes
// are the elements besides plain text (buttons, links, fields, items) in
// tree order, each with its depth below the window (or screen), at most
// maxNodes elements read in all; Truncated says there were more. Note says
// what was cut, or that the window shows no text this way. Width, Height
// and Scale are the full screenshot the positions are in.
type ReadScreenResult struct {
	App       string       `json:"app,omitempty"`
	Window    string       `json:"window,omitempty"`
	Text      string       `json:"text"`
	Nodes     []ScreenNode `json:"nodes"`
	Truncated bool         `json:"truncated"`
	Note      string       `json:"note,omitempty"`
	Width     int          `json:"width"`
	Height    int          `json:"height"`
	Scale     float64      `json:"scale"`
	// Progress is capability.ResultProgressNone when the text is what the
	// run's last read_screen returned.
	Progress string `json:"progress,omitempty"`
}

// DesktopActionResult answers click, move, drag, scroll, type, key, launch and wait_for: the
// screenshot after it (ScreenshotResult's fields, absent when the call
// asked for none), or why it could not be taken.
type DesktopActionResult struct {
	Success bool `json:"success"`
	// Steps is how many steps act did: all of them, since it fails at the
	// first that fails.
	Steps int `json:"steps,omitempty"`
	// Error is why act stopped early: the step that failed and how many
	// were done. Success is then false, and the screenshot shows where it
	// stopped.
	Error string `json:"error,omitempty"`
	// Clicked is the element a click by target landed on, such as
	// link "Followers" at 412, 230 (in the last full screenshot's pixels).
	Clicked string `json:"clicked,omitempty"`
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
// the step that sends, submits, deletes or pays, and the computer gives the
// person a moment to stop it. Type has none: typing alone submits nothing;
// the enter or click that follows does.
func consequentialProperty() map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "default": false,
		"description": "true when it sends, submits, deletes, pays or buys: the person gets a few seconds to cancel first. Not for opening, selecting, navigating, searching or typing."}
}

// targetSentence says when to name an element instead of a point.
const targetSentence = "Prefer target when the app has an accessibility tree: {\"text\": \"Followers\", \"role\": \"link\"} clicks the element with that name or value (exact before contains, focused window first), needs no coordinates and survives the page moving. " +
	"Several matches fail and list them: add role or text. Without a tree it fails: use x and y (also for canvases, images, maps). "

const pointSentence = "x and y are pixels of the last full screenshot, or of a zoom when you also pass that zoom's region. "

// ReadingRule is how a model reads what is on a screen, in the desktop
// operations' descriptions and the prompts of Runs that use a computer:
// zooming into strip after strip of a chat took a Run dozens of steps.
const ReadingRule = "To read what's on screen, get its text with read_screen (or screenshot with text) and scroll; don't zoom strip by strip. Zoom only to check a small detail."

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
		return "See the person's screen: a picture of a display, scaled to fit maxWidth × maxHeight. " +
			"A full screenshot (view full) sets the pixels every later x and y is in, until the next one. " +
			ReadingRule + " purpose read is sharp enough to read without zooming. " +
			"purpose read, text and region return a zoom (view zoom), a sharper picture: x and y stay in the full screenshot's pixels. " +
			"For a small target, zoom with a region around it, then click it with that region and x, y read off the zoom."
	case OpReadScreen:
		return "Read the screen as text from the accessibility tree of the focused window (scope screen: every window). " +
			fmt.Sprintf("text is the visible text in reading order, a line per element ending in its centre @x,y, at most %d KB; ", ScreenTextLimit>>10) +
			"nodes are the elements to act on (buttons, links, fields, items) with role, name, value and centre. " +
			"Use it to read messages, chats, pages and documents and to find what to click; it is cheaper than a screenshot. " + ReadingRule + " " +
			"When it fails because the app exposes no tree, don't call it again for that app: use screenshots, with text true to read them. " +
			"When the tree is too slow it returns OCR text of a picture instead (note says so)."
	case OpClick:
		return "Click: an element by what it says with target, or a point with x and y. " + targetSentence + pointSentence +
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
			"It returns once the app started, without a screenshot: opening the app needs nothing after it; wait_for its window only when a next step needs it."
	case OpAct:
		return fmt.Sprintf("Do several steps in order in one call, much faster than a call per step: use it for steps you are sure of, such as click a field, type, press enter. "+
			"Calls in one response run at the same time, so steps that must happen in order go in one act. "+
			"Each step has an op (click, move, drag, scroll, type, key, launch, wait or wait_for) and that action's arguments: target or x and y for a click, target for a type step to click that field first, text, keys, app and so on. "+
			"wait_for waits as the wait_for action does; wait pauses ms (at most %d, %d when the person's computer runs the steps): use it only when nothing visible marks a step done. "+
			"Such as: launch an app, wait_for its window, a shortcut, type, enter, wait_for the page title, click the next button by target. "+
			"Mark a step that sends, submits, deletes or pays consequential. The steps stop at the first that fails: success false, error says which, and the screenshot shows where they stopped.",
			MaximumWaitMs, LoopWaitMs)
	case OpWaitFor:
		return fmt.Sprintf("Wait on the computer, instead of taking screenshot after screenshot, until: a text or element appears (target; gone true: until it goes), read from the accessibility tree, or from the screen's text (OCR) when the app has no tree; "+
			"a window whose title or app contains window appears (or goes); or, with neither, the screen changes and then holds still (until change, the default) or just holds still (until settle). "+
			"It waits at most timeoutMs (default %d, at most %d) and returns one screenshot at the end, like an input action; success false with error when it ran out of time. Use it for anything loading or finishing.",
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
	if DesktopOpShowsAfter(op) && op != OpWaitFor {
		properties["screenshot"] = map[string]interface{}{"type": "boolean", "default": true,
			"description": "false skips the picture after it, between steps that need none."}
	}
	switch op {
	case OpScreenshot:
		properties["display"] = integer(0, MaximumDisplays-1, "Which display to capture, by index from displays; 0, the main display, when left out. Not with region.")
		properties["region"] = regionSchema("Part of the last full screenshot, in its pixels (never a zoom's), to see sharper.")
		purpose := enum(PurposeAct, PurposeRead)
		purpose["default"] = PurposeAct
		purpose["description"] = fmt.Sprintf("act: a quick picture to see where things are. read: larger (up to %d px) and sharper, to read text without zooming.", ReadScreenshotEdge)
		properties["purpose"] = purpose
		properties["text"] = map[string]interface{}{"type": "boolean", "default": false,
			"description": "Also return the text in the picture (OCR) as lines with their centre x, y: to read an app read_screen can't. Implies purpose read."}
		properties["maxWidth"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge,
			"description": fmt.Sprintf("%d when left out, %d to read.", DefaultScreenshotWidth, ReadScreenshotEdge)}
		properties["maxHeight"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge}
		format := enum(FormatJPEG, FormatPNG)
		format["default"] = FormatJPEG
		format["description"] = "png only to read tiny text exactly, for a region."
		properties["format"] = format
	case OpReadScreen:
		scope := enum(ScopeWindow, ScopeScreen)
		scope["default"] = ScopeWindow
		scope["description"] = "window reads the focused window; screen reads every window."
		properties["scope"] = scope
		properties["maxNodes"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumScreenNodes, "default": DefaultScreenNodes}
	case OpClick:
		properties["x"], properties["y"] = coordinate(""), coordinate("")
		properties["target"] = targetSchema("")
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
		properties["steps"] = map[string]interface{}{"type": "array", "minItems": 1, "items": actStepSchema(integer, enum, coordinate)}
	case OpWaitFor:
		for name, property := range waitForProperties(integer, enum) {
			properties[name] = property
		}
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
		"target":        targetSchema("click: the element to click. type: the field to click first. wait_for: what to wait for."),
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
		if name != "target" {
			properties[name] = property
		}
	}
	return map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"op"}, "properties": properties}
}

// waitForProperties are wait_for's arguments, as the action and act's
// wait_for steps take them.
func waitForProperties(integer func(int, int, string) map[string]interface{}, enum func(...string) map[string]interface{}) map[string]interface{} {
	until := enum(UntilChange, UntilSettle)
	until["default"] = UntilChange
	return map[string]interface{}{
		"target":    targetSchema(""),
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

// targetSchema is a Target's schema.
func targetSchema(description string) map[string]interface{} {
	schema := map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"text"},
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": ScreenTextBytes,
				"description": "Its label or name as shown, any case."},
			"role": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTargetRole,
				"description": "button, link, textbox, checkbox, menuitem, tab, window...; only when the text is not unique."},
		}}
	if description != "" {
		schema["description"] = description
	}
	return schema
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
			"width": integer, "height": integer, "scale": number, "display": integer, "note": str, "textNote": str, "progress": progress,
			"lines": map[string]interface{}{"type": "array", "items": object([]interface{}{"text", "x", "y", "width", "height"}, map[string]interface{}{
				"text": str, "x": integer, "y": integer, "width": integer, "height": integer,
			})},
			"view":   map[string]interface{}{"type": "string", "enum": []interface{}{ViewFull, ViewZoom}},
			"region": object([]interface{}{"x", "y", "width", "height"}, map[string]interface{}{"x": integer, "y": integer, "width": integer, "height": integer}),
			"displays": map[string]interface{}{"type": "array", "items": object([]interface{}{"index", "width", "height", "primary"}, map[string]interface{}{
				"index": integer, "width": integer, "height": integer, "primary": boolean,
			})},
		})
	case OpReadScreen:
		return object([]interface{}{"text", "nodes", "truncated", "width", "height", "scale"}, map[string]interface{}{
			"app": str, "window": str, "text": str, "note": str, "truncated": boolean, "width": integer, "height": integer, "scale": number, "progress": progress,
			"nodes": map[string]interface{}{"type": "array", "items": object([]interface{}{"depth", "role"}, map[string]interface{}{
				"depth": integer, "role": str, "name": str, "value": str, "x": integer, "y": integer,
				"width": integer, "height": integer, "focused": boolean, "disabled": boolean,
			})},
		})
	}
	if op == OpLaunch {
		return object([]interface{}{"success"}, map[string]interface{}{"success": boolean, "launched": str})
	}
	// An input action's result: success, and the screenshot after it.
	properties := map[string]interface{}{"success": boolean, "screenshotError": str, "screenNote": str}
	for name, property := range desktopOutputSchema(OpScreenshot)["properties"].(map[string]interface{}) {
		properties[name] = property
	}
	if op == OpAct {
		properties["steps"] = integer
		properties["error"] = str
	}
	if op == OpClick {
		properties["clicked"] = str
	}
	if op == OpWaitFor {
		properties["waitedMs"] = integer
		properties["error"] = str
	}
	return object([]interface{}{"success"}, properties)
}
