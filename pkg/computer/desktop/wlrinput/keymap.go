package wlrinput

import (
	"fmt"
	"sort"
	"strings"

	"github.com/axiom-studio/openseal/pkg/computer/desktop/keysym"
)

// The virtual keyboard brings its own keymap: a US layout on the evdev
// keycodes a real keyboard uses, so shortcuts that apps read by keycode
// land on the same keys, plus one spare keycode per further character
// typed, mapped when first needed. Keycodes here are evdev codes; XKB
// numbers each one 8 higher.

// key is one keycode of the keymap and the keysyms on its levels: the
// first unshifted, the second (if any) with shift.
type key struct {
	code uint32
	syms []uint32
}

// evdev codes of the keys the layout uses by name.
const (
	codeLeftCtrl  = 29
	codeLeftShift = 42
	codeLeftAlt   = 56
	codeCapsLock  = 58
	codeLeftMeta  = 125
)

// usLayout is the base layout.
var usLayout = func() []key {
	keys := []key{
		{1, []uint32{keysym.Named["escape"]}},
		{14, []uint32{keysym.Named["backspace"]}},
		{15, []uint32{keysym.Named["tab"]}},
		{28, []uint32{keysym.Named["enter"]}},
		{codeLeftCtrl, []uint32{keysym.Named["ctrl"]}},
		{codeLeftShift, []uint32{keysym.Named["shift"]}},
		{codeLeftAlt, []uint32{keysym.Named["alt"]}},
		{57, []uint32{keysym.Named["space"]}},
		{codeCapsLock, []uint32{keysym.Named["capslock"]}},
		{87, []uint32{keysym.Named["f11"]}},
		{88, []uint32{keysym.Named["f12"]}},
		{99, []uint32{keysym.Named["printscreen"]}},
		{102, []uint32{keysym.Named["home"]}},
		{103, []uint32{keysym.Named["up"]}},
		{104, []uint32{keysym.Named["pageup"]}},
		{105, []uint32{keysym.Named["left"]}},
		{106, []uint32{keysym.Named["right"]}},
		{107, []uint32{keysym.Named["end"]}},
		{108, []uint32{keysym.Named["down"]}},
		{109, []uint32{keysym.Named["pagedown"]}},
		{110, []uint32{keysym.Named["insert"]}},
		{111, []uint32{keysym.Named["delete"]}},
		{codeLeftMeta, []uint32{keysym.Named["cmd"]}},
	}
	for i := 1; i <= 10; i++ {
		keys = append(keys, key{uint32(58 + i), []uint32{keysym.Named[fmt.Sprintf("f%d", i)]}})
	}
	// Rows of the main block: the evdev code of each row's first key,
	// then each key's unshifted and shifted character.
	rows := []struct {
		first uint32
		keys  []string
	}{
		{2, []string{"1!", "2@", "3#", "4$", "5%", "6^", "7&", "8*", "9(", "0)", "-_", "=+"}},
		{16, []string{"qQ", "wW", "eE", "rR", "tT", "yY", "uU", "iI", "oO", "pP", "[{", "]}"}},
		{30, []string{"aA", "sS", "dD", "fF", "gG", "hH", "jJ", "kK", "lL", ";:", "'\"", "`~"}},
		{43, []string{"\\|", "zZ", "xX", "cC", "vV", "bB", "nN", "mM", ",<", ".>", "/?"}},
	}
	for _, row := range rows {
		for i, pair := range row.keys {
			keys = append(keys, key{row.first + uint32(i), []uint32{uint32(pair[0]), uint32(pair[1])}})
		}
	}
	return keys
}()

// Spare keycodes for characters the layout lacks, above every key a
// keyboard sends and within the 255 XKB (and Xwayland) allows.
const (
	firstSpare = 200
	lastSpare  = 247
)

// Core XKB modifier bits, fixed by their order in every keymap.
const (
	modShift   = 1 << 0
	modLock    = 1 << 1
	modControl = 1 << 2
	modMod1    = 1 << 3
	modMod4    = 1 << 6
)

// modifierBits is the modifier a modifier key's evdev code sets.
var modifierBits = map[uint32]uint32{
	codeLeftShift: modShift,
	codeLeftCtrl:  modControl,
	codeLeftAlt:   modMod1,
	codeLeftMeta:  modMod4,
}

// keymap is the virtual keyboard's layout: the base layout and the spare
// keycodes mapped so far.
type keymap struct {
	spare map[uint32]uint32 // keysym → evdev code
}

func newKeymap() *keymap { return &keymap{spare: map[uint32]uint32{}} }

// stroke is how to type a keysym: press code, with shift held when shift
// is set.
type stroke struct {
	code  uint32
	shift bool
}

// find is the stroke that types sym with the keymap as it is. unshifted
// asks for a key that gives sym with no shift, as a key in a combination
// must: ctrl+! is the ! key, not ctrl+shift+1.
func (k *keymap) find(sym uint32, unshifted bool) (stroke, bool) {
	for _, key := range usLayout {
		for level, s := range key.syms {
			if s != sym || (level == 1 && unshifted) {
				continue
			}
			return stroke{code: key.code, shift: level == 1}, true
		}
	}
	if code, ok := k.spare[sym]; ok {
		return stroke{code: code}, true
	}
	return stroke{}, false
}

// add maps sym on a spare keycode, clearing the earlier spares when none
// is left; the keymap must then be sent again.
func (k *keymap) add(sym uint32) stroke {
	if len(k.spare) > lastSpare-firstSpare {
		k.spare = map[uint32]uint32{}
	}
	code := uint32(firstSpare + len(k.spare))
	k.spare[sym] = code
	return stroke{code: code}
}

// text is the keymap in XKB's text format, as the virtual keyboard's
// keymap request carries it. Keysyms are written as numbers, which XKB
// reads as keysym values, so no keysym names are needed.
func (k *keymap) text() string {
	keys := append([]key(nil), usLayout...)
	for sym, code := range k.spare {
		keys = append(keys, key{code, []uint32{sym}})
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].code < keys[j].code })

	var b strings.Builder
	b.WriteString("xkb_keymap {\nxkb_keycodes \"openseal\" {\n\tminimum = 8;\n\tmaximum = 255;\n")
	for _, key := range keys {
		fmt.Fprintf(&b, "\t<K%d> = %d;\n", key.code+8, key.code+8)
	}
	b.WriteString("};\nxkb_types \"openseal\" { include \"complete\" };\n")
	b.WriteString("xkb_compat \"openseal\" { include \"complete\" };\n")
	b.WriteString("xkb_symbols \"openseal\" {\n")
	for _, key := range keys {
		syms := make([]string, len(key.syms))
		for i, sym := range key.syms {
			syms[i] = fmt.Sprintf("%#x", sym)
		}
		fmt.Fprintf(&b, "\tkey <K%d> { [ %s ] };\n", key.code+8, strings.Join(syms, ", "))
	}
	fmt.Fprintf(&b, "\tmodifier_map Shift { <K%d> };\n", codeLeftShift+8)
	fmt.Fprintf(&b, "\tmodifier_map Lock { <K%d> };\n", codeCapsLock+8)
	fmt.Fprintf(&b, "\tmodifier_map Control { <K%d> };\n", codeLeftCtrl+8)
	fmt.Fprintf(&b, "\tmodifier_map Mod1 { <K%d> };\n", codeLeftAlt+8)
	fmt.Fprintf(&b, "\tmodifier_map Mod4 { <K%d> };\n", codeLeftMeta+8)
	b.WriteString("};\n};\n")
	return b.String()
}
