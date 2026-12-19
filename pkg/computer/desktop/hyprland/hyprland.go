//go:build linux

package hyprland

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/atspi"
)

// maxReply bounds an IPC reply.
const maxReply = 4 << 20

// Running reports whether this session is Hyprland's.
func Running() bool { return os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") != "" }

// Client is a window as Hyprland's j/clients lists it; At and Size are in
// the layout's logical coordinates, without the border.
type Client struct {
	Address   string `json:"address"`
	At        [2]int `json:"at"`
	Size      [2]int `json:"size"`
	PID       int    `json:"pid"`
	Class     string `json:"class"`
	Title     string `json:"title"`
	Mapped    bool   `json:"mapped"`
	Hidden    bool   `json:"hidden"`
	Workspace struct {
		ID int `json:"id"`
	} `json:"workspace"`
	// FocusHistoryID is 0 for the focused window, then counts up by how
	// long ago each had the focus.
	FocusHistoryID int `json:"focusHistoryID"`
}

type monitor struct {
	ActiveWorkspace struct {
		ID int `json:"id"`
	} `json:"activeWorkspace"`
	SpecialWorkspace struct {
		ID int `json:"id"`
	} `json:"specialWorkspace"`
}

// socket is the path of Hyprland's request socket: under the runtime
// directory since Hyprland 0.40, under /tmp before.
func socket() (string, error) {
	signature := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")
	if signature == "" {
		return "", errors.New("this is not a Hyprland session")
	}
	for _, dir := range []string{os.Getenv("XDG_RUNTIME_DIR"), "/tmp"} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, "hypr", signature, ".socket.sock")
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errors.New("Hyprland's IPC socket is missing")
}

// send sends one IPC command and returns Hyprland's reply.
func send(ctx context.Context, command string) ([]byte, error) {
	path, err := socket()
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("reach Hyprland: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := io.WriteString(conn, command); err != nil {
		return nil, fmt.Errorf("ask Hyprland: %w", err)
	}
	reply, err := io.ReadAll(io.LimitReader(conn, maxReply))
	if err != nil {
		return nil, fmt.Errorf("read Hyprland's answer: %w", err)
	}
	return reply, nil
}

// request sends one IPC command, such as j/clients, and decodes its JSON
// reply into out.
func request(ctx context.Context, command string, out any) error {
	reply, err := send(ctx, command)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(reply, out); err != nil {
		return fmt.Errorf("read Hyprland's answer to %s: %w", command, err)
	}
	return nil
}

// Visible are the windows on a monitor's active (or special) workspace:
// those that can be on the screen now.
func Visible(ctx context.Context) ([]Client, error) {
	var clients []Client
	if err := request(ctx, "j/clients", &clients); err != nil {
		return nil, err
	}
	var monitors []monitor
	if err := request(ctx, "j/monitors", &monitors); err != nil {
		return nil, err
	}
	shown := map[int]bool{}
	for _, m := range monitors {
		shown[m.ActiveWorkspace.ID] = true
		if m.SpecialWorkspace.ID != 0 {
			shown[m.SpecialWorkspace.ID] = true
		}
	}
	visible := clients[:0]
	for _, c := range clients {
		if c.Mapped && !c.Hidden && shown[c.Workspace.ID] {
			visible = append(visible, c)
		}
	}
	return visible, nil
}

// Windows lists the visible windows from Hyprland's IPC, by app class and
// title, the most recently focused first.
type Windows struct{}

func (Windows) Windows(ctx context.Context) ([]desktop.Window, error) {
	clients, err := Visible(ctx)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(clients, func(i, j int) bool { return clients[i].FocusHistoryID < clients[j].FocusHistoryID })
	windows := make([]desktop.Window, 0, len(clients))
	for _, c := range clients {
		windows = append(windows, desktop.Window{App: c.Class, Title: c.Title, Focused: c.FocusHistoryID == 0, ID: c.Address})
	}
	return windows, nil
}

// Focus gives a listed window the keyboard focus, bringing it forward
// (and its workspace into view).
func (Windows) Focus(ctx context.Context, window desktop.Window) error {
	if window.ID == "" {
		return errors.New("the window has no Hyprland address")
	}
	reply, err := send(ctx, "dispatch focuswindow address:"+window.ID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(reply)) != "ok" {
		return fmt.Errorf("Hyprland did not focus the window: %s", strings.TrimSpace(string(reply)))
	}
	return nil
}

// placer places AT-SPI windows by the visible Hyprland windows.
type placer struct {
	clients []Client
	// toScreen maps the layout's logical coordinates to screen ones.
	toScreen func(image.Rectangle) image.Rectangle
}

// Place finds the window by its app's process and, when that process has
// several, its title. A window it can't tell apart gets no positions
// rather than another window's.
func (p placer) Place(window atspi.Window) (func(image.Rectangle) image.Rectangle, bool) {
	var found []Client
	for _, c := range p.clients {
		if window.PID != 0 && c.PID != window.PID {
			continue
		}
		found = append(found, c)
	}
	if len(found) != 1 {
		titled := found[:0:0]
		for _, c := range found {
			if c.Title == window.Title {
				titled = append(titled, c)
			}
		}
		found = titled
	}
	if len(found) != 1 {
		return nil, false
	}
	origin := image.Pt(found[0].At[0], found[0].At[1])
	return func(r image.Rectangle) image.Rectangle { return p.toScreen(r.Add(origin)) }, true
}

// Reader reads the accessibility tree with each element placed on the
// screen. Layout maps the layout's logical coordinates to the screen
// coordinates the screen backend uses (wlrscreen's FromLayout).
//
// AT-SPI's window coordinates start at the app's surface, which for an
// app that draws its own shadows (GTK outside a tiled layout) lies a
// shadow's width outside the window Hyprland places.
type Reader struct {
	Layout func(image.Rectangle) image.Rectangle
}

func (r Reader) Tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	clients, err := Visible(ctx)
	if err != nil {
		return desktop.Tree{}, fmt.Errorf("place windows on the screen: %w", err)
	}
	return atspi.Read(ctx, screen, maxNodes, placer{clients: clients, toScreen: r.Layout})
}

// Cursor says where the person's pointer is, from Hyprland's IPC
// (client.Cursor). Layout maps the layout's logical coordinates to the
// screen coordinates the screen backend uses, as Reader's does.
type Cursor struct {
	Layout func(image.Rectangle) image.Rectangle
}

func (c Cursor) Position(ctx context.Context) (image.Point, error) {
	var at struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := request(ctx, "j/cursorpos", &at); err != nil {
		return image.Point{}, fmt.Errorf("ask Hyprland where the pointer is: %w", err)
	}
	return pointToScreen(image.Pt(int(math.Floor(at.X)), int(math.Floor(at.Y))), c.Layout), nil
}

// pointToScreen maps a point of the layout to the screen: the top-left
// of the screen area its logical pixel covers.
func pointToScreen(at image.Point, layout func(image.Rectangle) image.Rectangle) image.Point {
	return layout(image.Rectangle{Min: at, Max: at.Add(image.Pt(1, 1))}).Min
}
