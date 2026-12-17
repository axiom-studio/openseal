// Package keysym maps keys and characters to X keysyms, the way X11
// (XTest), Wayland's RemoteDesktop portal and the virtual keyboard's XKB
// keymap name keys.
package keysym

import (
	"fmt"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// Named are the keysyms of the named keys.
var Named = map[string]uint32{
	"ctrl": 0xffe3, "shift": 0xffe1, "alt": 0xffe9, "cmd": 0xffeb,
	"enter": 0xff0d, "tab": 0xff09, "escape": 0xff1b, "backspace": 0xff08, "delete": 0xffff,
	"space": 0x20, "insert": 0xff63,
	"up": 0xff52, "down": 0xff54, "left": 0xff51, "right": 0xff53,
	"home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56,
	"capslock": 0xffe5, "printscreen": 0xff61,
	"f1": 0xffbe, "f2": 0xffbf, "f3": 0xffc0, "f4": 0xffc1, "f5": 0xffc2, "f6": 0xffc3,
	"f7": 0xffc4, "f8": 0xffc5, "f9": 0xffc6, "f10": 0xffc7, "f11": 0xffc8, "f12": 0xffc9,
}

// Rune is the keysym that types r: Latin-1 characters are their own
// keysym, every other character is 0x01000000 plus its code point.
func Rune(r rune) uint32 {
	switch r {
	case '\n', '\r':
		return Named["enter"]
	case '\t':
		return Named["tab"]
	case '\b':
		return Named["backspace"]
	}
	if (r >= 0x20 && r <= 0x7e) || (r >= 0xa0 && r <= 0xff) {
		return uint32(r)
	}
	return 0x01000000 | uint32(r)
}

// Of is the keysym of a key.
func Of(key desktop.Key) (uint32, error) {
	if key.Name == "" {
		return Rune(key.Rune), nil
	}
	sym, ok := Named[key.Name]
	if !ok {
		return 0, fmt.Errorf("%q is not a key", key.Name)
	}
	return sym, nil
}
