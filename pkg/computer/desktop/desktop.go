// Package desktop holds the types the bridge's screen control shares with
// the platform backends below it: displays, buttons, keys and the
// accessibility tree. It holds no backend and imports only the standard
// library; the bridge (pkg/computer/client) declares the interfaces it
// needs, and each backend package implements them for one platform:
//
//   - darwin (cgo): ScreenCaptureKit or CoreGraphics capture, CGEvent input,
//     the AX API, Vision text recognition.
//   - windows: GDI capture, SendInput, UI Automation over COM, and
//     Windows.Media.Ocr through PowerShell.
//   - x11: XShm capture and XTest input over the X protocol.
//   - wayland: the xdg-desktop-portal Screenshot and RemoteDesktop portals.
//   - wlrinput: input only, through the virtual pointer and keyboard of
//     wlroots-family compositors whose portal has no RemoteDesktop.
//   - wlrscreen: screenshots only, through wlr-screencopy on wlroots-family
//     compositors, much faster than the portal's.
//   - hyprland: the tree with positions on Hyprland, whose IPC says where
//     each window is.
//   - tesseract: text recognition on Linux, with the tesseract command.
//
// x11, wayland and hyprland read the tree with atspi; x11, wayland and wlrinput
// press keys by keysym. The binary picks and opens the backends and hands
// them to the bridge.
//
// The person's pointer stays theirs: atspi, darwin (AX) and windows (UI
// Automation) press, focus and type into elements without it, darwin
// also clicks a point by posting to the app there, and x11, darwin,
// windows and hyprland say where the pointer is, so the bridge puts it
// back after an action that needed it.
package desktop

import (
	"errors"
	"image"
)

// ErrUnsupported means this computer, or this build of the bridge, cannot
// see or drive the screen.
var ErrUnsupported = errors.New("seeing and using the screen is not supported on this computer")

// Display is one screen. Bounds are in the coordinates input uses: points
// on macOS, pixels elsewhere.
type Display struct {
	Bounds  image.Rectangle
	Primary bool
}

// Button is a pointer button.
type Button int

const (
	ButtonLeft Button = iota
	ButtonRight
	ButtonMiddle
)

// Key is a key to press: a named key (the modifiers ctrl, shift, alt and
// cmd, or one of enter, tab, escape, backspace, delete, space, insert, up,
// down, left, right, home, end, pageup, pagedown, f1–f12, capslock,
// printscreen), or a character when Name is empty.
type Key struct {
	Name string
	Rune rune
}

// Modifier reports whether k is a modifier key.
func (k Key) Modifier() bool {
	return k.Name == "ctrl" || k.Name == "shift" || k.Name == "alt" || k.Name == "cmd"
}

// Label is the key as a person names it.
func (k Key) Label() string {
	if k.Name != "" {
		return k.Name
	}
	return string(k.Rune)
}

// Node is one element of the accessibility tree. Bounds are in screen
// coordinates, empty when the platform does not say where it is.
type Node struct {
	Depth    int
	Role     string
	Name     string
	Value    string
	Bounds   image.Rectangle
	Focused  bool
	Disabled bool
	// Ref is the backend's own handle on the element, so it can act on it
	// later without the pointer (an AT-SPI object, a UI Automation runtime
	// id, an AX child path); "" when it has none.
	Ref string
}

// Tree is the accessibility tree of the focused window or of every window,
// at most the nodes asked for, in tree order.
type Tree struct {
	App       string
	Window    string
	Nodes     []Node
	Truncated bool
}

// ErrNoAction means an element can't do what was asked through the
// accessibility tree: it has no handle, no such action, or is gone. The
// bridge then uses the pointer or the keyboard instead.
var ErrNoAction = errors.New("the element can't do that through accessibility")

// TextLine is one line of text recognized in a picture (OCR). Bounds are
// in the picture's pixels.
type TextLine struct {
	Text   string
	Bounds image.Rectangle
}

// ErrNoOCR means this computer cannot recognize text in a picture: its
// platform has no text recognition, or what it needs is not installed.
var ErrNoOCR = errors.New("OCR isn't available on this computer")

// Window is a window on the screen as the desktop lists it: its app, its
// title and whether it has the focus. ID is the desktop's own handle on
// it, for focusing it (a WindowFocuser); "" where the desktop gives none.
type Window struct {
	App     string
	Title   string
	Focused bool
	ID      string
}
