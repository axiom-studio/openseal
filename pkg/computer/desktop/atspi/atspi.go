// Package atspi reads the Linux accessibility tree, AT-SPI, over D-Bus.
// X11 and Wayland sessions both use it.
package atspi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// AT-SPI, the Linux accessibility tree, lives on its own D-Bus bus, whose
// address the session bus hands out.
const (
	ifaceAccessible = "org.a11y.atspi.Accessible"
	ifaceComponent  = "org.a11y.atspi.Component"
	ifaceText       = "org.a11y.atspi.Text"
	// callTimeout bounds one call: a hung app must not stall the read.
	callTimeout = 2 * time.Second
	// textChars is how much of a field's text is read.
	textChars = 200
)

// AT-SPI states (AtspiStateType), as bits of GetState's two words.
const (
	stateActive    = 1
	stateEnabled   = 8
	stateFocusable = 11
	stateFocused   = 12
	stateShowing   = 25
)

// object is an accessible object: the bus name of its app and its path.
type object struct {
	Name string
	Path dbus.ObjectPath
}

type reader struct {
	ctx       context.Context
	conn      *dbus.Conn
	positions bool
	limit     int
	tree      desktop.Tree
}

// Read reads the focused window's tree (every window's when screen is
// set). positions is false where AT-SPI cannot say where things are on the
// screen (Wayland), so no node claims a position it does not have.
func Read(ctx context.Context, screen bool, maxNodes int, positions bool) (desktop.Tree, error) {
	session, err := dbus.ConnectSessionBus()
	if err != nil {
		return desktop.Tree{}, fmt.Errorf("connect to the session bus: %w", err)
	}
	var address string
	err = session.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address)
	session.Close()
	if err != nil {
		return desktop.Tree{}, fmt.Errorf("find the accessibility bus (is accessibility support, at-spi2-core, installed?): %w", err)
	}
	conn, err := dbus.Connect(address)
	if err != nil {
		return desktop.Tree{}, fmt.Errorf("connect to the accessibility bus: %w", err)
	}
	defer conn.Close()
	r := &reader{ctx: ctx, conn: conn, positions: positions, limit: maxNodes, tree: desktop.Tree{Nodes: []desktop.Node{}}}
	apps, err := r.children(object{Name: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"})
	if err != nil {
		return desktop.Tree{}, fmt.Errorf("read the accessibility tree: %w", err)
	}
	for _, app := range apps {
		windows, err := r.children(app)
		if err != nil {
			continue
		}
		for _, window := range windows {
			states := r.states(window)
			if !states[stateShowing] || (!screen && !states[stateActive]) {
				continue
			}
			if !screen {
				r.tree.App = r.name(app)
				r.tree.Window = r.name(window)
			}
			if !r.walk(window, 0) {
				return r.tree, nil
			}
			if !screen {
				return r.tree, nil
			}
		}
	}
	if !screen && r.tree.Window == "" {
		return r.tree, ErrNoTree
	}
	return r.tree, nil
}

// ErrNoTree is a read of the focused window that found none: no window has
// focus, or its app exposes no accessibility tree. Chromium and Electron
// apps build theirs only when accessibility was on as they started.
var ErrNoTree = errors.New("the focused app exposes no accessibility tree (an app such as Chrome started before accessibility was on shows none until it restarts); take a screenshot instead")

func (r *reader) call(ref object, method string, args ...interface{}) *dbus.Call {
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	return r.conn.Object(ref.Name, ref.Path).CallWithContext(ctx, method, 0, args...)
}

func (r *reader) children(ref object) ([]object, error) {
	var children []object
	err := r.call(ref, ifaceAccessible+".GetChildren").Store(&children)
	return children, err
}

func (r *reader) name(ref object) string {
	value, err := r.conn.Object(ref.Name, ref.Path).GetProperty(ifaceAccessible + ".Name")
	if err != nil {
		return ""
	}
	name, _ := value.Value().(string)
	return name
}

func (r *reader) states(ref object) map[int]bool {
	var words []uint32
	states := map[int]bool{}
	if r.call(ref, ifaceAccessible+".GetState").Store(&words) != nil {
		return states
	}
	for i, word := range words {
		for bit := 0; bit < 32; bit++ {
			if word&(1<<bit) != 0 {
				states[i*32+bit] = true
			}
		}
	}
	return states
}

// walk adds ref and what is below it, skipping what is not showing. It
// returns false once the limit is reached.
func (r *reader) walk(ref object, depth int) bool {
	if r.ctx.Err() != nil {
		r.tree.Truncated = true
		return false
	}
	states := r.states(ref)
	if !states[stateShowing] {
		return true
	}
	if len(r.tree.Nodes) >= r.limit {
		r.tree.Truncated = true
		return false
	}
	var role string
	_ = r.call(ref, ifaceAccessible+".GetRoleName").Store(&role)
	node := desktop.Node{Depth: depth, Role: role, Name: r.name(ref), Focused: states[stateFocused],
		Disabled: states[stateFocusable] && !states[stateEnabled]}
	if textual(role) {
		var text string
		if r.call(ref, ifaceText+".GetText", int32(0), int32(textChars)).Store(&text) == nil {
			node.Value = text
		}
	}
	if r.positions {
		var rect struct{ X, Y, Width, Height int32 }
		// Coordinate type 0 is the screen's.
		if r.call(ref, ifaceComponent+".GetExtents", uint32(0)).Store(&rect) == nil && rect.Width > 0 && rect.Height > 0 {
			node.Bounds = image.Rect(int(rect.X), int(rect.Y), int(rect.X+rect.Width), int(rect.Y+rect.Height))
		}
	}
	r.tree.Nodes = append(r.tree.Nodes, node)
	children, err := r.children(ref)
	if err != nil {
		return true
	}
	for _, child := range children {
		if !r.walk(child, depth+1) {
			return false
		}
	}
	return true
}

// textual roles hold text worth reading; a password field is never read.
func textual(role string) bool {
	switch strings.ToLower(role) {
	case "entry", "text", "spin button", "combo box", "editbar", "paragraph":
		return true
	}
	return false
}
