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
	// textChars is how much of an element's text is read: a long chat
	// message or paragraph whole.
	textChars = 2000
)

// AT-SPI states (AtspiStateType), as bits of GetState's two words.
const (
	stateActive    = 1
	stateEnabled   = 8
	stateFocusable = 11
	stateFocused   = 12
	stateShowing   = 25
)

// AT-SPI coordinate types (AtspiCoordType) of GetExtents.
const (
	coordScreen = 0
	coordWindow = 1
)

// Placer says where AT-SPI's elements are on the screen.
type Placer interface {
	// Place maps rectangles relative to window (AT-SPI's window
	// coordinates) to the screen coordinates input uses; ok is false
	// when it cannot tell where the window is, and its elements then have
	// no position.
	Place(window Window) (toScreen func(image.Rectangle) image.Rectangle, ok bool)
}

// Window is a top-level window as AT-SPI names it: its title and the
// process of its app, 0 when the bus doesn't say.
type Window struct {
	Title string
	PID   int
}

// OnScreen places elements where AT-SPI says they are on the screen,
// which it knows on X11. On Wayland apps can't know where their windows
// are, so there a Placer that asks the compositor places them.
var OnScreen Placer = onScreen{}

type onScreen struct{}

func (onScreen) Place(Window) (func(image.Rectangle) image.Rectangle, bool) {
	return func(r image.Rectangle) image.Rectangle { return r }, true
}

// object is an accessible object: the bus name of its app and its path.
type object struct {
	Name string
	Path dbus.ObjectPath
}

// handle is the object as desktop.Node.Ref holds it: its bus name and
// path, which stay valid while its app runs.
func (o object) handle() string { return o.Name + " " + string(o.Path) }

// parseHandle reads a handle back; ok is false for one handle didn't make.
func parseHandle(ref string) (object, bool) {
	name, path, ok := strings.Cut(ref, " ")
	if !ok || name == "" || !dbus.ObjectPath(path).IsValid() {
		return object{}, false
	}
	return object{Name: name, Path: dbus.ObjectPath(path)}, true
}

type reader struct {
	ctx    context.Context
	conn   *dbus.Conn
	placer Placer
	limit  int
	tree   desktop.Tree
	// coord and toScreen place the elements of the window being walked;
	// toScreen is nil when that window can't be placed.
	coord    uint32
	toScreen func(image.Rectangle) image.Rectangle
}

// Read reads the focused window's tree (every window's when screen is
// set). placer places elements on the screen: OnScreen on X11, one that
// asks the compositor on Wayland, nil where nothing can, so no node
// claims a position it does not have.
//
// Each read connects to the accessibility bus afresh, and connects once
// more when the bus drops the connection before the read gets its first
// answer: the bus may have restarted since the address was handed out.
func Read(ctx context.Context, screen bool, maxNodes int, placer Placer) (desktop.Tree, error) {
	var tree desktop.Tree
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var dropped bool
		tree, dropped, err = read(ctx, screen, maxNodes, placer)
		if !dropped {
			return tree, err
		}
	}
	return tree, fmt.Errorf("%w (%v)", ErrBusDropped, err)
}

// ErrBusDropped is a read the accessibility bus hung up on as soon as it
// was asked something. dbus-broker, which runs that bus on most current
// desktops, hangs up on a new connection when another connection of the
// same user has stopped reading its messages and they have used up the
// user's share of the bus: its log says "does not have the resources to
// receive a reply". Only restarting the app that stopped reading (or
// logging out) frees it.
var ErrBusDropped = errors.New("the accessibility bus closed the connection as soon as it was asked something. " +
	"This happens when another app connected to it has stopped reading its messages and used up this user's share of the bus " +
	"(journalctl --user shows dbus-broker saying a peer \"does not have the resources\"); restarting that app, or logging out and in, fixes it. " +
	"Until then, take a screenshot with text true to read the screen")

// read is one Read over a new connection; dropped says the bus closed it
// before the tree's root answered.
func read(ctx context.Context, screen bool, maxNodes int, placer Placer) (desktop.Tree, bool, error) {
	conn, err := connect(ctx)
	if err != nil {
		return desktop.Tree{}, false, err
	}
	defer conn.Close()
	r := &reader{ctx: ctx, conn: conn, placer: placer, limit: maxNodes, tree: desktop.Tree{Nodes: []desktop.Node{}}}
	apps, err := r.children(object{Name: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"})
	if err != nil {
		return desktop.Tree{}, !conn.Connected(), fmt.Errorf("read the accessibility tree: %w", err)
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
			title := r.name(window)
			if !screen {
				r.tree.App = r.name(app)
				r.tree.Window = title
			}
			r.place(app, title)
			if !r.walk(window, 0) {
				return r.tree, false, nil
			}
			if !screen {
				return r.tree, false, nil
			}
		}
	}
	if !screen && r.tree.Window == "" {
		return r.tree, false, ErrNoTree
	}
	return r.tree, false, nil
}

// connect connects to the accessibility bus, whose address the session
// bus's org.a11y.Bus hands out.
func connect(ctx context.Context) (*dbus.Conn, error) {
	session, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect to the session bus: %w", err)
	}
	var address string
	err = session.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address)
	session.Close()
	if err != nil {
		return nil, fmt.Errorf("find the accessibility bus (is accessibility support, at-spi2-core, installed?): %w", err)
	}
	conn, err := dbus.Connect(address)
	if err != nil {
		return nil, fmt.Errorf("connect to the accessibility bus: %w", err)
	}
	return conn, nil
}

// ErrNoTree is a read of the focused window that found none: no window has
// focus, or its app exposes no accessibility tree. Chromium and Electron
// apps build theirs only when accessibility was on as they started.
var ErrNoTree = errors.New("the focused app exposes no accessibility tree (an app such as Chrome started before accessibility was on shows none until it restarts); take a screenshot with text true to read its text instead")

// place sets how the elements of app's window titled title are placed.
func (r *reader) place(app object, title string) {
	r.coord, r.toScreen = coordScreen, nil
	switch {
	case r.placer == nil:
	case r.placer == OnScreen:
		r.toScreen, _ = OnScreen.Place(Window{})
	default:
		var pid uint32
		_ = r.conn.BusObject().CallWithContext(r.ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, app.Name).Store(&pid)
		if toScreen, ok := r.placer.Place(Window{Title: title, PID: int(pid)}); ok {
			r.coord, r.toScreen = coordWindow, toScreen
		}
	}
}

func (r *reader) call(ref object, method string, args ...interface{}) *dbus.Call {
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	return r.conn.Object(ref.Name, ref.Path).CallWithContext(ctx, method, 0, args...)
}

// getProperty reads a property within ctx and callTimeout: an app that
// stopped answering must not hold the caller.
func getProperty(ctx context.Context, conn *dbus.Conn, ref object, name string) (dbus.Variant, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	iface, prop := name[:strings.LastIndexByte(name, '.')], name[strings.LastIndexByte(name, '.')+1:]
	var value dbus.Variant
	err := conn.Object(ref.Name, ref.Path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, iface, prop).Store(&value)
	return value, err
}

func (r *reader) children(ref object) ([]object, error) {
	var children []object
	err := r.call(ref, ifaceAccessible+".GetChildren").Store(&children)
	return children, err
}

func (r *reader) name(ref object) string {
	value, err := getProperty(r.ctx, r.conn, ref, ifaceAccessible+".Name")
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
		Disabled: states[stateFocusable] && !states[stateEnabled], Ref: ref.handle()}
	// A field's text is what is in it; an element without a name, such as
	// a paragraph, a chat message or a web page's text, says what it shows
	// only through the Text interface.
	if textual(role) || (node.Name == "" && !secret(role)) {
		node.Value = r.text(ref)
	}
	// An element with nothing to say, a pane or a group, is only walked
	// through: it would use up the limit and tell the reader nothing.
	if node.Name != "" || node.Value != "" || node.Focused {
		if r.toScreen != nil {
			var rect struct{ X, Y, Width, Height int32 }
			if r.call(ref, ifaceComponent+".GetExtents", r.coord).Store(&rect) == nil && rect.Width > 0 && rect.Height > 0 {
				node.Bounds = r.toScreen(image.Rect(int(rect.X), int(rect.Y), int(rect.X+rect.Width), int(rect.Y+rect.Height)))
			}
		}
		r.tree.Nodes = append(r.tree.Nodes, node)
	}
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

// text is an element's text from the Text interface, at most textChars,
// without the object replacement characters that stand for its child
// elements; "" when it has none.
func (r *reader) text(ref object) string {
	var text string
	if r.call(ref, ifaceText+".GetText", int32(0), int32(textChars)).Store(&text) != nil {
		return ""
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "\uFFFC", " ")), " ")
}

// textual roles hold text worth reading besides their name: a field's
// label is its name and what is typed in it its text.
func textual(role string) bool {
	switch strings.ToLower(role) {
	case "entry", "text", "spin button", "combo box", "editbar", "paragraph":
		return true
	}
	return false
}

// secret is a password field, whose text is never read.
func secret(role string) bool { return strings.Contains(strings.ToLower(role), "password") }
