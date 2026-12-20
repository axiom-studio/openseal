// Package desktop holds the types the bridge's screen control shares with
// the platform backends below it: displays, buttons, keys and windows. It
// holds no backend and imports only the standard library; the bridge
// (pkg/computer/client) declares the interfaces it needs, and each backend
// package implements them for one platform:
//
//   - darwin (cgo): ScreenCaptureKit or CoreGraphics capture, CGEvent input.
//   - windows: GDI capture and SendInput.
//   - x11: XShm capture and XTest input over the X protocol.
//   - wayland: the xdg-desktop-portal Screenshot and RemoteDesktop portals.
//   - wlrinput: input only, through the virtual pointer and keyboard of
//     wlroots-family compositors whose portal has no RemoteDesktop.
//   - wlrscreen: screenshots only, through wlr-screencopy on wlroots-family
//     compositors, much faster than the portal's.
//   - hyprland: the windows and the pointer on Hyprland, from its IPC.
//
// The screen is only seen in pictures and driven only by the pointer and
// keyboard. x11, wayland and wlrinput press keys by keysym. The binary picks
// and opens the backends and hands them to the bridge.
//
// The person's pointer stays theirs: darwin clicks a point by posting to
// the app there, and x11, darwin, windows and hyprland say where the
// pointer is, so the bridge puts it back after an action that needed it.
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

// ErrNoAction means a backend can't do what was asked without the
// person's pointer, such as clicking a point no app window takes clicks
// at. The bridge then uses the pointer.
var ErrNoAction = errors.New("that can't be done without the pointer")

// Window is a window on the screen as the desktop lists it: its app, its
// title and whether it has the focus. ID is the desktop's own handle on
// it, for focusing it (a WindowFocuser); "" where the desktop gives none.
// Bounds are where it is, in the coordinates Display.Bounds use; empty
// where the desktop doesn't say.
type Window struct {
	App     string
	Title   string
	Focused bool
	ID      string
	Bounds  image.Rectangle
}
