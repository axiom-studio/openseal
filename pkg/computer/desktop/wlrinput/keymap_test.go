package wlrinput

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/keysym"
)

func TestFindTypesLayoutCharacters(t *testing.T) {
	k := newKeymap()
	cases := []struct {
		char rune
		want stroke
	}{
		{'a', stroke{code: 30}},
		{'A', stroke{code: 30, shift: true}},
		{'1', stroke{code: 2}},
		{'!', stroke{code: 2, shift: true}},
		{'?', stroke{code: 53, shift: true}},
		{' ', stroke{code: 57}},
		{'\n', stroke{code: 28}},
		{'\t', stroke{code: 15}},
	}
	for _, c := range cases {
		got, ok := k.find(keysym.Rune(c.char), false)
		if !ok || got != c.want {
			t.Errorf("find(%q) = %+v, %v; want %+v", c.char, got, ok, c.want)
		}
	}
}

func TestFindNamedKeysUnshifted(t *testing.T) {
	k := newKeymap()
	for name, code := range map[string]uint32{"ctrl": codeLeftCtrl, "shift": codeLeftShift, "cmd": codeLeftMeta, "f12": 88, "delete": 111} {
		sym, err := keysym.Of(desktop.Key{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := k.find(sym, true)
		if !ok || got != (stroke{code: code}) {
			t.Errorf("find(%s) = %+v, %v; want code %d", name, got, ok, code)
		}
	}
	// A key in a combination never needs a hidden shift: ! has no
	// unshifted key in the layout.
	if _, ok := k.find(keysym.Rune('!'), true); ok {
		t.Error("! was found unshifted")
	}
}

func TestAddMapsSpareKeycodes(t *testing.T) {
	k := newKeymap()
	euro := keysym.Rune('€')
	if _, ok := k.find(euro, false); ok {
		t.Fatal("€ is in the base layout")
	}
	first := k.add(euro)
	if first.code != firstSpare || first.shift {
		t.Fatalf("add(€) = %+v", first)
	}
	if got, ok := k.find(euro, true); !ok || got != first {
		t.Fatalf("find(€) after add = %+v, %v", got, ok)
	}
	if second := k.add(keysym.Rune('é')); second.code != firstSpare+1 {
		t.Fatalf("second spare = %d", second.code)
	}
	if !strings.Contains(k.text(), "key <K208> { [ 0x10020ac ] };") {
		t.Errorf("keymap lacks the spare key:\n%s", k.text())
	}
}

func TestAddClearsSparesWhenFull(t *testing.T) {
	k := newKeymap()
	for i := 0; i <= lastSpare-firstSpare; i++ {
		if s := k.add(0x1000100 + uint32(i)); s.code > lastSpare {
			t.Fatalf("spare %d got code %d", i, s.code)
		}
	}
	if s := k.add(0x1000200); s.code != firstSpare || len(k.spare) != 1 {
		t.Fatalf("after the spares ran out: %+v, %d mapped", s, len(k.spare))
	}
}

func TestKeymapText(t *testing.T) {
	text := newKeymap().text()
	for _, want := range []string{
		"xkb_keycodes", "minimum = 8;", "<K38> = 38;",
		"key <K38> { [ 0x61, 0x41 ] };", // a A on evdev 30
		"key <K10> { [ 0x31, 0x21 ] };", // 1 ! on evdev 2
		"key <K50> { [ 0xffe1 ] };",     // Shift_L
		"modifier_map Shift { <K50> };",
		"modifier_map Control { <K37> };",
		"modifier_map Mod1 { <K64> };",
		"modifier_map Mod4 { <K133> };",
		"include \"complete\"",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("keymap lacks %q", want)
		}
	}
	codes := map[uint32]bool{}
	for _, key := range usLayout {
		if codes[key.code] {
			t.Errorf("evdev code %d is in the layout twice", key.code)
		}
		codes[key.code] = true
		if key.code+8 > 255 || key.code >= firstSpare {
			t.Errorf("evdev code %d collides with the spares or XKB's range", key.code)
		}
	}
}

func TestEveryNamedKeyIsInTheLayout(t *testing.T) {
	k := newKeymap()
	for name, sym := range keysym.Named {
		if _, ok := k.find(sym, true); !ok {
			t.Errorf("%s has no key in the layout", name)
		}
	}
}
