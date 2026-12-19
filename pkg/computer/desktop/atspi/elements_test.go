package atspi

import (
	"context"
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

func TestHandleRoundTrips(t *testing.T) {
	ref := object{Name: ":1.42", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/7")}
	back, ok := parseHandle(ref.handle())
	if !ok || back != ref {
		t.Fatalf("parseHandle(%q) = %+v, %v", ref.handle(), back, ok)
	}
	for _, bad := range []string{"", ":1.42", " /a", ":1.42 not-a-path"} {
		if _, ok := parseHandle(bad); ok {
			t.Errorf("parseHandle(%q) took a handle Read never makes", bad)
		}
	}
}

func TestPressPicksTheClickActionElseTheFirst(t *testing.T) {
	type action = struct{ Name, Description, KeyBinding string }
	for _, c := range []struct {
		actions []action
		want    int
	}{
		{[]action{{Name: "showmenu"}, {Name: "Click"}}, 1},
		{[]action{{Name: "toggle"}, {Name: "activate"}}, 1},
		{[]action{{Name: "expand or contract"}}, 0},
		{nil, -1},
	} {
		if got := pressIndex(c.actions); got != c.want {
			t.Errorf("pressIndex(%v) = %d, want %d", c.actions, got, c.want)
		}
	}
}

func TestElementWithoutAHandleCantBeActedOn(t *testing.T) {
	err := Elements{}.Press(context.Background(), desktop.Node{Role: "push button", Name: "Save"})
	if !errors.Is(err, desktop.ErrNoAction) {
		t.Fatalf("Press without a handle = %v, want ErrNoAction", err)
	}
}
