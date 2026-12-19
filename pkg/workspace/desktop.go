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
// Coordinates are always in the pixels of the last full screenshot (of a
// whole display): screenshot states its size and scale, and click, move,
// drag, scroll, act's steps and a screenshot's region take x and y in that
// picture. A region screenshot is a zoomed picture for reading; it never
// becomes the space coordinates are in, so a model that zooms twice still
// clicks where the full screenshot showed. A click (and act's click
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
	// OpWaitFor is a step of act only: wait until an element appears on
	// screen, or goes, or until the screen changes and settles.
	OpWaitFor = "wait_for"
)

// DesktopOps are the desktop operations in the order tools list them.
var DesktopOps = []string{OpScreenshot, OpReadScreen, OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpAct}

// ActStepOps are the ops an act step may have, in the order its schema
// lists them.
var ActStepOps = []string{OpClick, OpMove, OpDrag, OpScroll, OpType, OpKey, OpLaunch, OpWait, OpWaitFor}

// DesktopOpReads reports whether a desktop op only looks at the screen. The
// others move the pointer or type, and change the computer.
func DesktopOpReads(op string) bool { return op == OpScreenshot || op == OpReadScreen }

// DesktopOpShowsAfter reports whether op's result carries a screenshot of
// the screen after it: every input action but launch, which returns once
// the app started, before its window shows.
func DesktopOpShowsAfter(op string) bool { return !DesktopOpReads(op) && op != OpLaunch }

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
// last full screenshot's pixels, or for click an element Target, and what
// to do there. Screenshot false, here and in TypeInput and KeyInput, leaves
// out the screenshot after it.
type PointerInput struct {
	X         *int     `json:"x,omitempty"`
	Y         *int     `json:"y,omitempty"`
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
	// Gone and TimeoutMs are wait_for's, with Target.
	Gone      bool `json:"gone,omitempty"`
	TimeoutMs int  `json:"timeoutMs,omitempty"`
	// Expect is what the screen shows once the step worked, such as
	// "Replies shows Voice selected". A computer with a decider checks it
	// before the next step and stops there when it is not so; one without
	// leaves it to the screenshot after act.
	Expect string `json:"expect,omitempty"`
}

// MaximumExpect bounds an act step's expect.
const MaximumExpect = 300

// Pointer is the step as click, move, drag or scroll take it.
func (s ActStep) Pointer() PointerInput {
	return PointerInput{X: s.X, Y: s.Y, Target: s.Target, ToX: s.ToX, ToY: s.ToY, Button: s.Button, Clicks: s.Clicks, Modifiers: s.Modifiers,
		Direction: s.Direction, Amount: s.Amount, Consequential: s.Consequential}
}

// Typing is the step as type takes it.
func (s ActStep) Typing() TypeInput { return TypeInput{Text: s.Text} }

// Press is the step as key takes it.
func (s ActStep) Press() KeyInput {
	return KeyInput{Keys: s.Keys, Repeat: s.Repeat, Consequential: s.Consequential}
}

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
// ViewZoom for a region, which is not: Region is then the part of the full
// screenshot it shows, in that screenshot's pixels.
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

// DesktopActionResult answers click, move, drag, scroll, type, key and launch: the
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
	// Decided is what a decider on the computer chose for act's steps:
	// the element each target meant and each expect it checked.
	Decided []DecidedStep `json:"decided,omitempty"`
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

// DecidedStep is one choice a decider made for an act step: the element
// its target meant (Found), or that its expect held (Expect).
type DecidedStep struct {
	// Step is the act step, from 1.
	Step int `json:"step"`
	// By is models.DecidedExact (named on screen, no model asked) or
	// models.DecidedModel (the decision model chose).
	By         string  `json:"by"`
	Found      string  `json:"found,omitempty"`
	Expect     string  `json:"expect,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	DurationMS int64   `json:"durationMs,omitempty"`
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
			Description:  ComputerPreamble + desktopDescription(op) + description(DesktopOpShowsAfter(op), afterSentence),
			InputSchema:  input,
			OutputSchema: desktopOutputSchema(op),
		})
	}
	return operations
}

// consequentialProperty is click's and key's consequential: the model marks
// the step that sends, submits, deletes or pays, and the computer gives the
// person a moment to stop it. Type has none: typing alone submits nothing;
// the enter or click that follows does.
func consequentialProperty() map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "default": false,
		"description": "Set true when this step sends a message or email, submits a form, deletes something, or pays or buys; " +
			"the person then gets a few seconds to cancel it before it happens, so the step waits that long. Leave it out for every other step: " +
			"opening, selecting, choosing an account to sign in with, navigating, searching and typing are not consequential."}
}

// targetSentence says when to name an element instead of a point.
const targetSentence = "Prefer target when the app exposes its accessibility tree (read_screen or wait_for works for it): target {\"text\": \"Followers\", \"role\": \"link\"} " +
	"clicks the centre of the element on screen whose name or value is that text (an exact match before one that contains it, the focused window first; role, such as button, link, textbox, checkbox or menuitem, narrows it), " +
	"needs no screenshot coordinates and is not thrown off when the page moved. When several elements match, it fails and lists them: add role or more text, or use x and y. " +
	"When the computer cannot read the tree, it fails and says so: then use x and y, as for canvases, images, maps and anything without text. "

const pointSentence = "x and y are pixels of the last full screenshot (0,0 is its top-left), never of a zoomed region, so take a screenshot first and use its coordinates, or the centre of an element from read_screen. "

// ReadingRule is how a model reads what is on a screen, in the desktop
// operations' descriptions and the prompts of Runs that use a computer:
// zooming into strip after strip of a chat took a Run dozens of steps.
const ReadingRule = "To read what's on screen, get its text with read_screen (or screenshot with text) and scroll; don't zoom strip by strip. Zoom only to check a small detail."

// afterSentence ends every input action's description.
const afterSentence = " Returns a new full screenshot of the screen after it, like screenshot's, whose pixels later coordinates are in, " +
	"unless the screen looks as in the last picture you were shown: then screenNote says \"" + ScreenUnchanged + "\", no picture comes back and that last picture still shows the screen " +
	"(after a click, it had no visible effect). Set screenshot false only when you do several steps in a row and need no picture in between."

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
		return "See the person's screen: returns a picture of a display, scaled to fit maxWidth × maxHeight, with its width, height and scale. " +
			"Every later click, move, drag, scroll, act step and region takes x and y in this picture's pixels, until the next full screenshot. " +
			ReadingRule + " A screenshot with purpose read is sharp enough to read without zooming. " +
			"To check a small detail, take a screenshot of a region of the full one: it is captured again in more detail as a zoomed picture (view zoom), " +
			"but coordinates still refer to the full screenshot, never to the zoomed picture."
	case OpReadScreen:
		return "Read what the person's screen says, as text, from the accessibility tree of the focused window (or every window with scope screen). " +
			fmt.Sprintf("text is all the visible text in reading order, a line per element ending in its centre as @x,y in the last full screenshot's pixels, at most %d KB; ", ScreenTextLimit>>10) +
			"nodes are the elements to act on (buttons, links, fields, items), each with its role, name, value and centre (no position where the computer cannot place them). " +
			"It is how to read messages, chats, pages and documents. " + ReadingRule + " " +
			"It is also cheaper than a screenshot for finding buttons, fields and links. " +
			"Some apps expose little or no tree: when it fails because the focused app exposes no tree, don't call it again for that app: use screenshots, with text true to read them. " +
			"When the tree doesn't answer in time, it returns the text recognized in a picture of the screen instead (note says so), its lines as nodes."
	case OpClick:
		return "Click on the person's screen: an element by what it says with target, or a point with x and y. " + targetSentence +
			"Otherwise " + pointSentence + "Set clicks to 2 for a double click and 3 to select a line; hold modifiers such as cmd or shift while clicking."
	case OpMove:
		return "Move the pointer to a point on the person's screen without clicking, such as to open a menu or tooltip that shows on hover. " + pointSentence
	case OpDrag:
		return "Press the left button at x,y, move to toX,toY and release: drag a file, a slider or a selection. " + pointSentence
	case OpScroll:
		return "Scroll at a point on the person's screen: the pointer moves there and the wheel turns amount notches in direction. " + pointSentence
	case OpType:
		return "Type text on the person's computer into whatever has keyboard focus, as if on a keyboard; click the field first. " +
			"For Enter, Tab or shortcuts use key."
	case OpKey:
		return "Press a key or a combination on the person's computer, such as enter, escape, ctrl+c, cmd+space or ctrl+shift+t. " +
			"Join keys with +. Modifiers: ctrl, shift, alt, cmd (Command on macOS, the Windows or Super key elsewhere). Keys: a single letter, digit or symbol, or " +
			strings.Join(NamedKeys, ", ") + "."
	case OpLaunch:
		return "Open an app installed on the person's computer by its name, such as kitty, Terminal, Google Chrome or Slack: one call instead of searching menus, shortcuts or commands. " +
			"app may also be what the app is, such as terminal or browser, when only one installed app is that. " +
			"An app that is already running usually comes to the front. When the name matches no app, or several, it fails and lists the installed apps it could mean: launch one of them by its name. " +
			"It returns as soon as the app is started, without waiting for its window and without a screenshot: the next look at the screen shows it once it is up, and in act a wait_for of its window waits for it."
	case OpAct:
		return fmt.Sprintf("Do several steps on the person's screen in one go, in order: use it for steps you are sure of, such as click a field, type, press enter. "+
			"It is much faster than a call per step. Calls in the same turn run at the same time, so steps that must happen in order go in one act. "+
			"Each step has an op (click, move, drag, scroll, type, key, launch, wait or wait_for) and that action's arguments: target or x and y for a click (as click takes them), target for a type step to click that field first, x and y in the last full screenshot's pixels for the others, text, keys, app and so on; "+
			"wait pauses ms milliseconds, at most %d, and at most %d when the person's computer runs the steps itself: wait for what a step should show with wait_for instead, and use wait only for a short pause when nothing visible marks a step done. "+
			"wait_for waits until an element whose name or value contains target's text (and whose role contains target's role, when given) is on screen, or is gone with gone true, reading the accessibility tree, for at most timeoutMs (default %d, at most %d); "+
			"without target it waits for the screen to change and settle. An app that exposes no accessibility tree (read_screen says so) hides its text from wait_for and click targets: "+
			"for it wait_for without target, then take a screenshot and click x and y. Use wait_for between steps whose result you can predict, "+
			"such as launch an app, wait_for its window, a keyboard shortcut, type, return, wait_for the page title, then click the next button by target. "+
			"Mark a step that sends, submits, deletes or pays consequential, as with click and key. "+
			"A step's expect says what the screen shows once it worked; the computer checks it when it can and stops there when it is not so. The steps stop at the first that fails, "+
			"and success false with error says which, with the screenshot where they stopped. "+ReadingRule,
			MaximumWaitMs, LoopWaitMs, DefaultWaitForMs, MaximumWaitForMs)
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
	coordinate := func(axis string) map[string]interface{} {
		return integer(0, 100000, axis+" in the last full screenshot's pixels.")
	}
	var required []interface{}
	properties := map[string]interface{}{}
	if DesktopOpShowsAfter(op) {
		properties["screenshot"] = map[string]interface{}{"type": "boolean", "default": true,
			"description": "Return a screenshot after it. Leave it out; false skips the picture."}
	}
	switch op {
	case OpScreenshot:
		properties["display"] = integer(0, MaximumDisplays-1, "Which display to capture, by index from displays; 0, the main display, when left out. Not with region.")
		properties["region"] = map[string]interface{}{"type": "object", "additionalProperties": false,
			"required": []interface{}{"x", "y", "width", "height"},
			"properties": map[string]interface{}{
				"x": integer(0, 100000, ""), "y": integer(0, 100000, ""),
				"width": integer(1, 100000, ""), "height": integer(1, 100000, ""),
			},
			"description": "Part of the last full screenshot, in its pixels (never a zoomed picture's), to capture again in more detail. The zoomed picture does not change what later coordinates refer to. Leave out for the whole display."}
		purpose := enum(PurposeAct, PurposeRead)
		purpose["default"] = PurposeAct
		purpose["description"] = fmt.Sprintf("act for a quick picture to see where things are and click. read to read the text on screen: the whole display larger (at most %d pixels on its longer edge) and sharper, so text is legible without zooming in, but a larger picture; a region at its full detail.", ReadScreenshotEdge)
		properties["purpose"] = purpose
		properties["text"] = map[string]interface{}{"type": "boolean", "default": false,
			"description": "Also recognize the text in the picture (OCR) and return it as lines, each with its text and centre x, y in the full screenshot's pixels. " +
				"Use it to read an app whose text read_screen can't get, such as one that exposes no accessibility tree. It takes the picture as purpose read does, and recognizes the text at the screen's own resolution."}
		properties["maxWidth"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge,
			"description": fmt.Sprintf("%d when left out, %d with purpose read or text; up to %d for the screen's full resolution.", DefaultScreenshotWidth, ReadScreenshotEdge, MaximumScreenshotEdge)}
		properties["maxHeight"] = map[string]interface{}{"type": "integer", "minimum": MinimumScreenshotEdge, "maximum": MaximumScreenshotEdge,
			"description": fmt.Sprintf("%d when left out, %d with purpose read or text; up to %d for the screen's full resolution.", DefaultScreenshotHeight, ReadScreenshotEdge, MaximumScreenshotEdge)}
		format := enum(FormatJPEG, FormatPNG)
		format["default"] = FormatJPEG
		format["description"] = "Leave it jpeg: it is much smaller and faster. png only when you must read tiny text exactly, and then for a region."
		properties["format"] = format
	case OpReadScreen:
		scope := enum(ScopeWindow, ScopeScreen)
		scope["default"] = ScopeWindow
		scope["description"] = "window reads the focused window; screen reads every window."
		properties["scope"] = scope
		properties["maxNodes"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumScreenNodes, "default": DefaultScreenNodes}
	case OpClick:
		properties["x"], properties["y"] = coordinate("Horizontal position; with y, instead of target"), coordinate("Vertical position; with x, instead of target")
		properties["target"] = targetSchema("The element to click, instead of x and y.")
		button := enum(ButtonLeft, ButtonRight, ButtonMiddle)
		button["default"] = ButtonLeft
		properties["button"] = button
		properties["clicks"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumClicks, "default": 1}
		properties["modifiers"] = map[string]interface{}{"type": "array", "uniqueItems": true, "maxItems": len(Modifiers), "items": enum(Modifiers...),
			"description": "Keys held during the click."}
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
		properties["amount"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumScrollAmount, "default": DefaultScrollAmount,
			"description": "Wheel notches; one is a few lines."}
	case OpType:
		required = []interface{}{"text"}
		properties["text"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTypeText}
	case OpKey:
		required = []interface{}{"keys"}
		properties["keys"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64, "pattern": `^[^+\s]+(\+[^+\s]+)*$|^\+$`,
			"description": "A key or combination joined with +, such as enter, ctrl+c or cmd+shift+4."}
		properties["repeat"] = map[string]interface{}{"type": "integer", "minimum": 1, "maximum": MaximumKeyRepeat, "default": 1,
			"description": "How many times to press it, such as 3 for down three times."}
		properties["consequential"] = consequentialProperty()
	case OpLaunch:
		required = []interface{}{"app"}
		properties["app"] = map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumAppName,
			"description": "The app's name as its menu shows it, such as Firefox or Visual Studio Code, or what it is, such as terminal."}
	case OpAct:
		required = []interface{}{"steps"}
		properties["steps"] = map[string]interface{}{"type": "array", "minItems": 1, "items": actStepSchema(integer, enum, coordinate)}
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
		"target":        targetSchema("click: the element to click, instead of x and y. type: the field to click before typing. wait_for: the element to wait for; leave out to wait for the screen to change and settle."),
		"x":             coordinate("Horizontal position (start of a drag)"),
		"y":             coordinate("Vertical position (start of a drag)"),
		"toX":           coordinate("A drag's horizontal end"),
		"toY":           coordinate("A drag's vertical end"),
		"button":        button,
		"clicks":        integer(1, MaximumClicks, "click: 2 for a double click."),
		"modifiers":     map[string]interface{}{"type": "array", "uniqueItems": true, "maxItems": len(Modifiers), "items": enum(Modifiers...), "description": "click: keys held during the click."},
		"direction":     enum(ScrollUp, ScrollDown, ScrollLeft, ScrollRight),
		"amount":        integer(1, MaximumScrollAmount, "scroll: wheel notches."),
		"text":          map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTypeText, "description": "type: the text."},
		"gone":          map[string]interface{}{"type": "boolean", "default": false, "description": "wait_for: wait until no such element is on screen."},
		"timeoutMs":     integer(1, MaximumWaitForMs, fmt.Sprintf("wait_for: how long to wait at most, in milliseconds; %d when left out.", DefaultWaitForMs)),
		"keys":          map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64, "description": "key: a key or combination such as enter or ctrl+c."},
		"repeat":        integer(1, MaximumKeyRepeat, "key: how many times."),
		"app":           map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumAppName, "description": "launch: the app's name, as launch takes it."},
		"consequential": consequentialProperty(),
		"ms":            integer(1, MaximumWaitMs, "wait: how long, in milliseconds."),
		"expect": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumExpect,
			"description": "What the screen shows once this step worked, such as \"Replies shows Voice selected\"; leave out when the next step shows it anyway."},
	}
	return map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"op"}, "properties": properties}
}

// targetSchema is a Target's schema.
func targetSchema(description string) map[string]interface{} {
	return map[string]interface{}{"type": "object", "additionalProperties": false, "required": []interface{}{"text"},
		"description": description,
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": ScreenTextBytes,
				"description": "What the element says: its label or name as shown, such as Followers or Save. Any case."},
			"role": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": MaximumTargetRole,
				"description": "The kind of element, such as button, link, textbox, checkbox, menuitem, tab or window; leave out when the text is unique."},
		}}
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
		properties["decided"] = map[string]interface{}{"type": "array", "items": object([]interface{}{"step", "by"}, map[string]interface{}{
			"step": integer, "by": str, "found": str, "expect": str, "confidence": number, "durationMs": integer,
		})}
	}
	if op == OpClick {
		properties["clicked"] = str
	}
	return object([]interface{}{"success"}, properties)
}
