//go:build linux

package x11

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xinerama"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
	"github.com/kbinani/screenshot"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/atspi"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/keysym"
)

// Desktop drives an X11 session: XTest fakes the pointer and keyboard, and
// github.com/kbinani/screenshot captures over XShm. Screen coordinates are
// the root window's.
type Desktop struct {
	mu     sync.Mutex
	conn   *xgb.Conn
	root   xproto.Window
	width  int
	height int
	minKey xproto.Keycode
	maxKey xproto.Keycode
	// perKey and syms are the keyboard mapping, read once and again after
	// a spare keycode is remapped.
	perKey int
	syms   []xproto.Keysym
}

// Open connects to the X display named by DISPLAY.
func Open() (*Desktop, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("connect to the X display: %w", err)
	}
	if err := xtest.Init(conn); err != nil {
		conn.Close()
		return nil, errors.New("the X server lacks the XTEST extension the bridge uses to move the pointer and type")
	}
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	x := &Desktop{conn: conn, root: screen.Root, width: int(screen.WidthInPixels), height: int(screen.HeightInPixels),
		minKey: setup.MinKeycode, maxKey: setup.MaxKeycode}
	if err := x.readMapping(); err != nil {
		conn.Close()
		return nil, err
	}
	return x, nil
}

func (x *Desktop) Close() error {
	x.conn.Close()
	return nil
}

// screens are the Xinerama screens in root coordinates, the first being
// the one kbinani/screenshot measures from; the whole root window when
// Xinerama is missing.
func (x *Desktop) screens() []image.Rectangle {
	whole := []image.Rectangle{image.Rect(0, 0, x.width, x.height)}
	if err := xinerama.Init(x.conn); err != nil {
		return whole
	}
	reply, err := xinerama.QueryScreens(x.conn).Reply()
	if err != nil || reply.Number == 0 {
		return whole
	}
	rects := make([]image.Rectangle, 0, len(reply.ScreenInfo))
	for _, info := range reply.ScreenInfo {
		rects = append(rects, image.Rect(int(info.XOrg), int(info.YOrg), int(info.XOrg)+int(info.Width), int(info.YOrg)+int(info.Height)))
	}
	return rects
}

func (x *Desktop) Displays(context.Context) ([]desktop.Display, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	rects := x.screens()
	displays := make([]desktop.Display, len(rects))
	for i, rect := range rects {
		displays[i] = desktop.Display{Bounds: rect, Primary: i == 0}
	}
	return displays, nil
}

func (x *Desktop) Capture(_ context.Context, area image.Rectangle, _ image.Point) (image.Image, error) {
	x.mu.Lock()
	origin := x.screens()[0].Min
	x.mu.Unlock()
	// kbinani/screenshot measures from the first Xinerama screen.
	picture, err := screenshot.CaptureRect(area.Sub(origin))
	if err != nil {
		return nil, fmt.Errorf("capture the screen: %w", err)
	}
	return picture, nil
}

// fake sends one XTest event and waits until the server has handled it.
func (x *Desktop) fake(kind byte, detail byte, at image.Point) error {
	if err := xtest.FakeInputChecked(x.conn, kind, detail, 0, x.root, int16(at.X), int16(at.Y), 0).Check(); err != nil {
		return fmt.Errorf("send input to the X server: %w", err)
	}
	return nil
}

func (x *Desktop) MoveTo(_ context.Context, at image.Point) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.fake(xproto.MotionNotify, 0, at)
}

// Position is where the person's pointer is on the root window, so the
// bridge can put it back after borrowing it (client.Cursor).
func (x *Desktop) Position(context.Context) (image.Point, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	reply, err := xproto.QueryPointer(x.conn, x.root).Reply()
	if err != nil {
		return image.Point{}, fmt.Errorf("ask the X server where the pointer is: %w", err)
	}
	return image.Pt(int(reply.RootX), int(reply.RootY)), nil
}

// X pointer buttons: 1 left, 2 middle, 3 right, 4–7 the wheel up, down,
// left and right.
func xButton(button desktop.Button) byte {
	switch button {
	case desktop.ButtonRight:
		return 3
	case desktop.ButtonMiddle:
		return 2
	}
	return 1
}

func (x *Desktop) Button(_ context.Context, button desktop.Button, down bool, _ int) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	kind := byte(xproto.ButtonRelease)
	if down {
		kind = xproto.ButtonPress
	}
	return x.fake(kind, xButton(button), image.Point{})
}

func (x *Desktop) Scroll(ctx context.Context, dx, dy int) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	turn := func(button byte, notches int) error {
		for i := 0; i < notches; i++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := x.fake(xproto.ButtonPress, button, image.Point{}); err != nil {
				return err
			}
			if err := x.fake(xproto.ButtonRelease, button, image.Point{}); err != nil {
				return err
			}
		}
		return nil
	}
	vertical, horizontal := byte(5), byte(7)
	if dy < 0 {
		vertical, dy = 4, -dy
	}
	if dx < 0 {
		horizontal, dx = 6, -dx
	}
	if err := turn(vertical, dy); err != nil {
		return err
	}
	return turn(horizontal, dx)
}

func (x *Desktop) readMapping() error {
	count := int(x.maxKey) - int(x.minKey) + 1
	reply, err := xproto.GetKeyboardMapping(x.conn, x.minKey, byte(count)).Reply()
	if err != nil {
		return fmt.Errorf("read the keyboard mapping: %w", err)
	}
	x.perKey, x.syms = int(reply.KeysymsPerKeycode), reply.Keysyms
	return nil
}

// keycode finds the key and shift level that type sym: level 0 unshifted,
// 1 shifted.
func (x *Desktop) keycode(sym uint32) (xproto.Keycode, int, bool) {
	for i := 0; x.perKey > 0 && i < len(x.syms); i++ {
		level := i % x.perKey
		if level > 1 || uint32(x.syms[i]) != sym {
			continue
		}
		return x.minKey + xproto.Keycode(i/x.perKey), level, true
	}
	return 0, 0, false
}

// spareKeycode is a keycode with no keysym, for typing a character the
// keyboard layout lacks.
func (x *Desktop) spareKeycode() (xproto.Keycode, bool) {
	for code := int(x.maxKey); code >= int(x.minKey); code-- {
		start := (code - int(x.minKey)) * x.perKey
		empty := true
		for _, sym := range x.syms[start : start+x.perKey] {
			empty = empty && sym == 0
		}
		if empty {
			return xproto.Keycode(code), true
		}
	}
	return 0, false
}

func (x *Desktop) key(code xproto.Keycode, down bool) error {
	kind := byte(xproto.KeyRelease)
	if down {
		kind = xproto.KeyPress
	}
	return x.fake(kind, byte(code), image.Point{})
}

func (x *Desktop) Key(_ context.Context, key desktop.Key, down bool) error {
	sym, err := keysym.Of(key)
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	// In a combination the modifiers are explicit: ctrl+a presses a, never
	// a hidden shift.
	code, _, ok := x.keycode(sym)
	if !ok {
		return fmt.Errorf("the keyboard layout has no key for %s; type the character with type instead", key.Label())
	}
	return x.key(code, down)
}

// tap types the character of sym: with shift when the layout puts it on
// the shifted level, and on a spare keycode, mapped for the moment, when
// the layout lacks it.
func (x *Desktop) tap(sym uint32) error {
	code, level, ok := x.keycode(sym)
	if !ok {
		spare, found := x.spareKeycode()
		if !found {
			return fmt.Errorf("the keyboard layout cannot type keysym %#x", sym)
		}
		mapping := make([]xproto.Keysym, x.perKey)
		for i := range mapping {
			mapping[i] = xproto.Keysym(sym)
		}
		if err := xproto.ChangeKeyboardMappingChecked(x.conn, 1, spare, byte(x.perKey), mapping).Check(); err != nil {
			return fmt.Errorf("map a key for keysym %#x: %w", sym, err)
		}
		defer func() {
			// Clients read the key with the mapping they last heard of.
			time.Sleep(20 * time.Millisecond)
			_ = xproto.ChangeKeyboardMappingChecked(x.conn, 1, spare, byte(x.perKey), make([]xproto.Keysym, x.perKey)).Check()
		}()
		// Clients apply the new mapping when its MappingNotify arrives.
		time.Sleep(20 * time.Millisecond)
		code, level = spare, 0
	}
	if level == 1 {
		shift, _, found := x.keycode(keysym.Named["shift"])
		if !found {
			return errors.New("the keyboard layout has no shift key")
		}
		if err := x.key(shift, true); err != nil {
			return err
		}
		defer func() { _ = x.key(shift, false) }()
	}
	if err := x.key(code, true); err != nil {
		return err
	}
	return x.key(code, false)
}

func (x *Desktop) Type(ctx context.Context, text string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, r := range text {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := x.tap(keysym.Rune(r)); err != nil {
			return err
		}
	}
	return nil
}

func (x *Desktop) Tree(ctx context.Context, screen bool, maxNodes int) (desktop.Tree, error) {
	return atspi.Read(ctx, screen, maxNodes, atspi.OnScreen)
}
