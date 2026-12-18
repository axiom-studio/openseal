//go:build linux

package wayland

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/atspi"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/keysym"
)

// Desktop drives a Wayland session through xdg-desktop-portal: the
// Screenshot portal takes pictures, and a RemoteDesktop session (with one
// shared monitor, for absolute pointer positions) moves the pointer and
// presses keys. A compositor lets no app do either on its own; the person
// approves each portal once, and the RemoteDesktop session lasts as long as
// the bridge runs.
//
// Screen coordinates are the pixels of the portal's screenshot. Pointer
// positions are scaled from them to the shared monitor's, which is exact
// when the computer has one monitor; with several, screen control refuses
// rather than click in the wrong place.
type Desktop struct {
	mu   sync.Mutex
	conn *dbus.Conn
	// size is the last screenshot's size, the screen coordinates' extent.
	size image.Point
	// session is the RemoteDesktop session, once the person approved it,
	// and stream its shared monitor.
	session dbus.ObjectPath
	stream  uint32
	logical image.Point
}

const (
	portalName        = "org.freedesktop.portal.Desktop"
	portalPath        = "/org/freedesktop/portal/desktop"
	portalScreenshot  = "org.freedesktop.portal.Screenshot"
	portalRemote      = "org.freedesktop.portal.RemoteDesktop"
	portalScreenCast  = "org.freedesktop.portal.ScreenCast"
	portalRequest     = "org.freedesktop.portal.Request"
	portalSession     = "org.freedesktop.portal.Session"
	evdevButtonLeft   = 0x110
	evdevButtonRight  = 0x111
	evdevButtonMiddle = 0x112
)

var portalTokens atomic.Uint64

// Open connects to the session bus; nothing is asked of the person until
// the first screenshot or action.
func Open() (*Desktop, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect to the session bus for the desktop portal: %w", err)
	}
	return &Desktop{conn: conn}, nil
}

// RemoteDesktop reports whether the desktop portal offers the
// RemoteDesktop portal this backend drives input through. Some do not
// (xdg-desktop-portal-hyprland and -wlr among them); the binary then
// drives input another way or not at all.
func (w *Desktop) RemoteDesktop(ctx context.Context) bool {
	var version dbus.Variant
	err := w.conn.Object(portalName, portalPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, portalRemote, "version").Store(&version)
	return err == nil
}

func (w *Desktop) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.session != "" {
		_ = w.conn.Object(portalName, w.session).Call(portalSession+".Close", 0).Err
		w.session = ""
	}
	return w.conn.Close()
}

// request calls a portal method whose answer comes later as a Response
// signal on a Request object, and returns that answer. options gets the
// handle_token that names the Request.
func (w *Desktop) request(ctx context.Context, method string, options map[string]dbus.Variant, args ...interface{}) (map[string]dbus.Variant, error) {
	token := fmt.Sprintf("openseal%d", portalTokens.Add(1))
	options["handle_token"] = dbus.MakeVariant(token)
	sender := strings.ReplaceAll(strings.TrimPrefix(w.conn.Names()[0], ":"), ".", "_")
	expected := dbus.ObjectPath(portalPath + "/request/" + sender + "/" + token)
	match := []dbus.MatchOption{dbus.WithMatchInterface(portalRequest), dbus.WithMatchMember("Response")}
	if err := w.conn.AddMatchSignalContext(ctx, match...); err != nil {
		return nil, err
	}
	defer func() { _ = w.conn.RemoveMatchSignal(match...) }()
	signals := make(chan *dbus.Signal, 8)
	w.conn.Signal(signals)
	defer w.conn.RemoveSignal(signals)

	var handle dbus.ObjectPath
	if err := w.conn.Object(portalName, portalPath).CallWithContext(ctx, method, 0, append(args, options)...).Store(&handle); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	for {
		select {
		case <-ctx.Done():
			_ = w.conn.Object(portalName, handle).Call(portalRequest+".Close", 0).Err
			return nil, fmt.Errorf("the person did not answer the desktop's request in time: %w", ctx.Err())
		case signal := <-signals:
			if signal.Path != handle && signal.Path != expected {
				continue
			}
			if len(signal.Body) < 2 {
				return nil, fmt.Errorf("%s: the portal's answer is malformed", method)
			}
			code, _ := signal.Body[0].(uint32)
			results, _ := signal.Body[1].(map[string]dbus.Variant)
			switch code {
			case 0:
				return results, nil
			case 1:
				return nil, errors.New("the person declined the desktop's request to share the screen or control the computer")
			}
			return nil, fmt.Errorf("%s failed in the desktop portal", method)
		}
	}
}

// screenshot takes a picture of the whole desktop.
func (w *Desktop) screenshot(ctx context.Context) (image.Image, error) {
	results, err := w.request(ctx, portalScreenshot+".Screenshot", map[string]dbus.Variant{
		"interactive": dbus.MakeVariant(false),
		"modal":       dbus.MakeVariant(false),
	}, "")
	if err != nil {
		return nil, err
	}
	uri, _ := results["uri"].Value().(string)
	location, err := url.Parse(uri)
	if err != nil || location.Scheme != "file" {
		return nil, fmt.Errorf("the screenshot portal answered %q, not a file", uri)
	}
	file, err := os.Open(location.Path)
	if err != nil {
		return nil, err
	}
	defer os.Remove(location.Path)
	defer file.Close()
	picture, err := png.Decode(file)
	if err != nil {
		return nil, fmt.Errorf("read the screenshot: %w", err)
	}
	w.size = picture.Bounds().Size()
	return picture, nil
}

// Displays is the whole desktop as one display, measured by a screenshot
// the first time.
func (w *Desktop) Displays(ctx context.Context) ([]desktop.Display, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.size == (image.Point{}) {
		if _, err := w.screenshot(ctx); err != nil {
			return nil, err
		}
	}
	return []desktop.Display{{Bounds: image.Rectangle{Max: w.size}, Primary: true}}, nil
}

type subImager interface {
	SubImage(image.Rectangle) image.Image
}

func (w *Desktop) Capture(ctx context.Context, area image.Rectangle, _ image.Point) (image.Image, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	picture, err := w.screenshot(ctx)
	if err != nil {
		return nil, err
	}
	area = area.Add(picture.Bounds().Min).Intersect(picture.Bounds())
	if cropper, ok := picture.(subImager); ok {
		return cropper.SubImage(area), nil
	}
	return nil, errors.New("the screenshot cannot be cropped")
}

// connect starts the RemoteDesktop session, asking the person once.
func (w *Desktop) connect(ctx context.Context) error {
	if w.session != "" {
		return nil
	}
	created, err := w.request(ctx, portalRemote+".CreateSession", map[string]dbus.Variant{
		"session_handle_token": dbus.MakeVariant(fmt.Sprintf("openseal%d", portalTokens.Add(1))),
	})
	if err != nil {
		return err
	}
	handle, _ := created["session_handle"].Value().(string)
	if handle == "" {
		if path, ok := created["session_handle"].Value().(dbus.ObjectPath); ok {
			handle = string(path)
		}
	}
	if handle == "" {
		return errors.New("the remote desktop portal made no session")
	}
	session := dbus.ObjectPath(handle)
	if _, err := w.request(ctx, portalRemote+".SelectDevices", map[string]dbus.Variant{
		// 1 keyboard | 2 pointer.
		"types": dbus.MakeVariant(uint32(3)),
	}, session); err != nil {
		return err
	}
	// A shared monitor gives the pointer absolute positions.
	if _, err := w.request(ctx, portalScreenCast+".SelectSources", map[string]dbus.Variant{
		"types":    dbus.MakeVariant(uint32(1)),
		"multiple": dbus.MakeVariant(false),
	}, session); err != nil {
		return err
	}
	started, err := w.request(ctx, portalRemote+".Start", map[string]dbus.Variant{}, session, "")
	if err != nil {
		return err
	}
	var streams []struct {
		Node       uint32
		Properties map[string]dbus.Variant
	}
	if value, ok := started["streams"]; !ok || value.Store(&streams) != nil || len(streams) != 1 {
		return errors.New("share exactly one monitor when the desktop asks, so the pointer goes where it should")
	}
	var size struct{ Width, Height int32 }
	if value, ok := streams[0].Properties["size"]; !ok || value.Store(&size) != nil || size.Width <= 0 || size.Height <= 0 {
		return errors.New("the desktop shared a monitor without its size")
	}
	w.session, w.stream, w.logical = session, streams[0].Node, image.Pt(int(size.Width), int(size.Height))
	return nil
}

// notify sends one input event on the session; a session the desktop has
// closed is dropped, so the next action asks again.
func (w *Desktop) notify(ctx context.Context, method string, args ...interface{}) error {
	if err := w.connect(ctx); err != nil {
		return err
	}
	call := w.conn.Object(portalName, portalPath).CallWithContext(ctx, portalRemote+"."+method, 0,
		append([]interface{}{w.session, map[string]dbus.Variant{}}, args...)...)
	if call.Err != nil {
		w.session = ""
		return fmt.Errorf("the desktop refused the input (%v); try again to start a new session", call.Err)
	}
	return nil
}

func (w *Desktop) MoveTo(ctx context.Context, at image.Point) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.connect(ctx); err != nil {
		return err
	}
	if w.size == (image.Point{}) {
		if _, err := w.screenshot(ctx); err != nil {
			return err
		}
	}
	// The screenshot covers the whole desktop and the stream one monitor;
	// they agree only when that monitor is the whole desktop.
	desktop := float64(w.size.X) / float64(w.size.Y)
	monitor := float64(w.logical.X) / float64(w.logical.Y)
	if math.Abs(desktop-monitor) > 0.02*monitor {
		return errors.New("on Wayland, the bridge can only control a computer with one monitor for now")
	}
	scale := float64(w.logical.X) / float64(w.size.X)
	return w.notify(ctx, "NotifyPointerMotionAbsolute", w.stream, float64(at.X)*scale, float64(at.Y)*scale)
}

func (w *Desktop) Button(ctx context.Context, button desktop.Button, down bool, _ int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	code := int32(evdevButtonLeft)
	switch button {
	case desktop.ButtonRight:
		code = evdevButtonRight
	case desktop.ButtonMiddle:
		code = evdevButtonMiddle
	}
	return w.notify(ctx, "NotifyPointerButton", code, pressed(down))
}

func pressed(down bool) uint32 {
	if down {
		return 1
	}
	return 0
}

func (w *Desktop) Scroll(ctx context.Context, dx, dy int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Axis 0 is vertical and 1 horizontal; positive steps go down and right.
	if dy != 0 {
		if err := w.notify(ctx, "NotifyPointerAxisDiscrete", uint32(0), int32(dy)); err != nil {
			return err
		}
	}
	if dx != 0 {
		return w.notify(ctx, "NotifyPointerAxisDiscrete", uint32(1), int32(dx))
	}
	return nil
}

func (w *Desktop) Key(ctx context.Context, key desktop.Key, down bool) error {
	sym, err := keysym.Of(key)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.notify(ctx, "NotifyKeyboardKeysym", int32(sym), pressed(down))
}

func (w *Desktop) Type(ctx context.Context, text string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range text {
		sym := int32(keysym.Rune(r))
		if err := w.notify(ctx, "NotifyKeyboardKeysym", sym, uint32(1)); err != nil {
			return err
		}
		if err := w.notify(ctx, "NotifyKeyboardKeysym", sym, uint32(0)); err != nil {
			return err
		}
	}
	return nil
}

// Tree reads AT-SPI without positions: on Wayland apps can't place their
// windows on the screen, and the portal can't either. On a compositor
// whose IPC can, the binary reads through a Placer instead (hyprland).
func (w *Desktop) Tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	return atspi.Read(ctx, screen, maxNodes, nil)
}
