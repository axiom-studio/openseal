//go:build linux

package wlrinput

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/keysym"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/wlwire"
)

// Displays is the screen the coordinates come from: the screenshot
// backend's displays, in the screen coordinates input is given in.
type Displays interface {
	Displays(ctx context.Context) ([]desktop.Display, error)
}

// Interfaces this package binds.
const (
	ifaceSeat            = "wl_seat"
	ifaceOutput          = "wl_output"
	ifaceXDGOutputs      = "zxdg_output_manager_v1"
	ifaceVirtualPointer  = "zwlr_virtual_pointer_manager_v1"
	ifaceVirtualKeyboard = "zwp_virtual_keyboard_manager_v1"
)

// Request and event opcodes, by interface.
const (
	displaySync, displayGetRegistry      = 0, 1
	displayError                         = 0
	registryBind                         = 0
	registryGlobal, registryGlobalRemove = 0, 1
	callbackDone                         = 0
	xdgOutputsGet                        = 1
	xdgOutputPosition, xdgOutputSize     = 0, 1
	xdgOutputName                        = 3
	pointerManagerCreate                 = 0
	pointerManagerCreateWithOutput       = 2
	pointerMotionAbsolute                = 1
	pointerButton                        = 2
	pointerFrame                         = 4
	pointerAxisSource                    = 5
	pointerAxisDiscrete                  = 7
	pointerDestroy                       = 8
	keyboardManagerCreate                = 0
	keyboardKeymap                       = 0
	keyboardKey                          = 1
	keyboardModifiers                    = 2
	keyboardDestroy                      = 3
)

const (
	evdevButtonLeft   = 0x110
	evdevButtonRight  = 0x111
	evdevButtonMiddle = 0x112
	// A wheel notch moves the axis 15 units, as libinput reports one.
	notchValue = 15
)

// Input drives the pointer and keyboard of a wlroots-family compositor.
// Screen coordinates are those of the screenshot backend it is given:
// MoveTo maps them onto the monitor under them, so with several monitors
// the pointer lands on the right one.
type Input struct {
	mu     sync.Mutex
	screen Displays
	start  time.Time

	c        *wlwire.Conn
	registry uint32
	globals  map[uint32]global
	seat     uint32
	// pointers is the virtual pointer per output's global name; 0 holds
	// the one bound to no output, for compositors at version 1.
	pointerManager uint32
	pointerVersion uint32
	pointers       map[uint32]uint32
	// current is the pointer of the last motion; held the pointer each
	// held button was pressed on, which must also release it.
	current  uint32
	held     map[desktop.Button]uint32
	outputs  []*wlOutput
	xdg      uint32
	keyboard uint32
	keys     *keymap
	// down are the evdev codes held; depressed and locked the modifier
	// bits they make.
	down      map[uint32]bool
	depressed uint32
	locked    uint32
	// changed is set when outputs appear, so the layout is read again.
	changed bool
}

type global struct {
	iface   string
	version uint32
}

// wlOutput is a bound monitor and its xdg-output.
type wlOutput struct {
	global   uint32
	id, xdg  uint32
	name     string
	position image.Point
	size     image.Point
}

// Open connects to the compositor and makes a virtual pointer and
// keyboard. It is also the probe: it fails with desktop.ErrUnsupported
// when the compositor offers no virtual pointer and keyboard, as GNOME
// and KDE do not.
func Open(screen Displays) (*Input, error) {
	in := &Input{screen: screen, start: time.Now(), keys: newKeymap()}
	if err := in.connect(); err != nil {
		return nil, err
	}
	return in, nil
}

// connect opens the connection and the devices, the first time and again
// after the compositor closed the last one.
func (in *Input) connect() error {
	c, err := wlwire.Dial()
	if err != nil {
		return err
	}
	in.c, in.globals = c, map[uint32]global{}
	in.pointers, in.held, in.down = map[uint32]uint32{}, map[desktop.Button]uint32{}, map[uint32]bool{}
	in.outputs, in.current, in.depressed, in.locked = nil, 0, 0, 0
	if err := in.setup(); err != nil {
		_ = c.Close()
		in.c = nil
		return err
	}
	return nil
}

func (in *Input) setup() error {
	in.registry = in.c.NewID()
	if err := in.c.Send(1, displayGetRegistry, new(wlwire.Message).Uint(in.registry), -1); err != nil {
		return err
	}
	if err := in.roundtrip(); err != nil {
		return err
	}
	var pointers, keyboards, outputs, seat uint32
	for name, g := range in.globals {
		switch g.iface {
		case ifaceVirtualPointer:
			pointers, in.pointerVersion = name, min(g.version, 2)
		case ifaceVirtualKeyboard:
			keyboards = name
		case ifaceXDGOutputs:
			outputs = name
		case ifaceSeat:
			if seat == 0 || name < seat {
				seat = name
			}
		}
	}
	if pointers == 0 || keyboards == 0 || outputs == 0 || seat == 0 {
		return fmt.Errorf("%w (the Wayland compositor offers no virtual pointer and keyboard, and its desktop portal no remote desktop)", desktop.ErrUnsupported)
	}
	var err error
	if in.seat, err = in.bind(seat, 1); err != nil {
		return err
	}
	if in.pointerManager, err = in.bind(pointers, in.pointerVersion); err != nil {
		return err
	}
	if in.xdg, err = in.bind(outputs, min(in.globals[outputs].version, 3)); err != nil {
		return err
	}
	keyboardManager, err := in.bind(keyboards, 1)
	if err != nil {
		return err
	}
	for name, g := range in.globals {
		if g.iface == ifaceOutput {
			if err := in.addOutput(name); err != nil {
				return err
			}
		}
	}
	in.keyboard = in.c.NewID()
	if err := in.c.Send(keyboardManager, keyboardManagerCreate, new(wlwire.Message).Uint(in.seat).Uint(in.keyboard), -1); err != nil {
		return err
	}
	if err := in.uploadKeymap(); err != nil {
		return err
	}
	return in.sync()
}

func (in *Input) bind(name, version uint32) (uint32, error) {
	id := in.c.NewID()
	m := new(wlwire.Message).Uint(name).String(in.globals[name].iface).Uint(version).Uint(id)
	return id, in.c.Send(in.registry, registryBind, m, -1)
}

func (in *Input) addOutput(name uint32) error {
	id, err := in.bind(name, 1)
	if err != nil {
		return err
	}
	out := &wlOutput{global: name, id: id, xdg: in.c.NewID()}
	if err := in.c.Send(in.xdg, xdgOutputsGet, new(wlwire.Message).Uint(out.xdg).Uint(id), -1); err != nil {
		return err
	}
	in.outputs, in.changed = append(in.outputs, out), true
	return nil
}

func (in *Input) removeOutput(name uint32) {
	for i, out := range in.outputs {
		if out.global != name {
			continue
		}
		if pointer, ok := in.pointers[name]; ok {
			_ = in.c.Send(pointer, pointerDestroy, nil, -1)
			delete(in.pointers, name)
			if in.current == pointer {
				in.current = 0
			}
		}
		in.outputs = append(in.outputs[:i], in.outputs[i+1:]...)
		return
	}
}

// sync waits until the compositor has handled every request so far, and
// again while outputs it announced are still describing themselves.
func (in *Input) sync() error {
	for {
		in.changed = false
		if err := in.roundtrip(); err != nil {
			return err
		}
		if !in.changed {
			return nil
		}
	}
}

// roundtrip sends wl_display.sync and handles events until its callback.
func (in *Input) roundtrip() error {
	callback := in.c.NewID()
	if err := in.c.Send(1, displaySync, new(wlwire.Message).Uint(callback), -1); err != nil {
		return err
	}
	for {
		e, err := in.c.Read()
		if err != nil {
			return err
		}
		if e.Object == callback && e.Opcode == callbackDone {
			return nil
		}
		if err := in.handle(e); err != nil {
			return err
		}
	}
}

func (in *Input) handle(e wlwire.Event) error {
	a := &wlwire.Args{Body: e.Body}
	switch {
	case e.Object == 1 && e.Opcode == displayError:
		a.Uint()
		code := a.Uint()
		return wlwire.Lost{Err: fmt.Errorf("the Wayland compositor refused the input (error %d: %s)", code, a.String())}
	case e.Object == in.registry && e.Opcode == registryGlobal:
		name, iface := a.Uint(), a.String()
		in.globals[name] = global{iface: iface, version: a.Uint()}
		if iface == ifaceOutput && in.xdg != 0 {
			return in.addOutput(name)
		}
	case e.Object == in.registry && e.Opcode == registryGlobalRemove:
		name := a.Uint()
		delete(in.globals, name)
		in.removeOutput(name)
	default:
		for _, out := range in.outputs {
			if e.Object != out.xdg {
				continue
			}
			switch e.Opcode {
			case xdgOutputPosition:
				out.position = image.Pt(int(a.Int()), int(a.Int()))
			case xdgOutputSize:
				out.size = image.Pt(int(a.Int()), int(a.Int()))
			case xdgOutputName:
				out.name = a.String()
			}
		}
	}
	return nil
}

// layout is the outputs that have described themselves.
func (in *Input) layout() []output {
	outputs := make([]output, 0, len(in.outputs))
	for _, out := range in.outputs {
		if out.size.X > 0 && out.size.Y > 0 {
			outputs = append(outputs, output{name: out.name, bounds: image.Rectangle{Min: out.position, Max: out.position.Add(out.size)}})
		}
	}
	return outputs
}

// described is in.outputs as layout lists them, for finding the output a
// target is on.
func (in *Input) described() []*wlOutput {
	outputs := make([]*wlOutput, 0, len(in.outputs))
	for _, out := range in.outputs {
		if out.size.X > 0 && out.size.Y > 0 {
			outputs = append(outputs, out)
		}
	}
	return outputs
}

func (in *Input) Close() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.c == nil {
		return nil
	}
	in.releaseAll()
	for _, pointer := range in.pointers {
		_ = in.c.Send(pointer, pointerDestroy, nil, -1)
	}
	_ = in.c.Send(in.keyboard, keyboardDestroy, nil, -1)
	_ = in.roundtrip()
	err := in.c.Close()
	in.c = nil
	return err
}

// releaseAll lets go of every button and key still held, so none stays
// down when the devices go away.
func (in *Input) releaseAll() {
	for button, pointer := range in.held {
		_ = in.c.Send(pointer, pointerButton, new(wlwire.Message).Uint(in.now()).Uint(evdevButton(button)).Uint(0), -1)
		_ = in.c.Send(pointer, pointerFrame, nil, -1)
	}
	for code := range in.down {
		_ = in.sendKey(code, false)
	}
}

func (in *Input) now() uint32 { return uint32(time.Since(in.start).Milliseconds()) }

// do runs one action on a live connection and waits until the compositor
// has handled it; a connection the compositor closed is opened again for
// the next action.
func (in *Input) do(action func() error) error {
	if in.c == nil {
		if err := in.connect(); err != nil {
			return err
		}
	}
	err := action()
	if err == nil {
		err = in.sync()
	}
	var gone wlwire.Lost
	if errors.As(err, &gone) {
		_ = in.c.Close()
		in.c = nil
	}
	return err
}

// screenBounds is the union of the screenshot backend's displays.
func (in *Input) screenBounds(ctx context.Context) (image.Rectangle, error) {
	displays, err := in.screen.Displays(ctx)
	if err != nil {
		return image.Rectangle{}, err
	}
	var whole image.Rectangle
	for _, d := range displays {
		whole = whole.Union(d.Bounds)
	}
	return whole, nil
}

func (in *Input) MoveTo(ctx context.Context, at image.Point) error {
	screen, err := in.screenBounds(ctx)
	if err != nil {
		return err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.do(func() error {
		// Monitors may have come or gone since the last action.
		if err := in.sync(); err != nil {
			return err
		}
		layout := in.layout()
		t, err := place(at, screen, layout)
		if err != nil {
			return err
		}
		pointer, err := in.pointerFor(t, layout)
		if err != nil {
			return err
		}
		if in.pointerVersion < 2 {
			t = t.relative(layout)
		}
		m := new(wlwire.Message).Uint(in.now()).Uint(t.x).Uint(t.y).Uint(uint32(t.extent.X)).Uint(uint32(t.extent.Y))
		if err := in.c.Send(pointer, pointerMotionAbsolute, m, -1); err != nil {
			return err
		}
		in.current = pointer
		return in.c.Send(pointer, pointerFrame, nil, -1)
	})
}

// pointerFor is the virtual pointer that moves to t: one bound to t's
// output, whose motion the compositor maps onto that output alone, or the
// one bound to none, mapped onto the whole layout.
func (in *Input) pointerFor(t target, layout []output) (uint32, error) {
	key, m := uint32(0), new(wlwire.Message).Uint(in.seat)
	opcode := uint16(pointerManagerCreate)
	if in.pointerVersion >= 2 {
		out := in.described()[t.output]
		key, opcode = out.global, pointerManagerCreateWithOutput
		m.Uint(out.id)
	}
	if pointer, ok := in.pointers[key]; ok {
		return pointer, nil
	}
	pointer := in.c.NewID()
	if err := in.c.Send(in.pointerManager, opcode, m.Uint(pointer), -1); err != nil {
		return 0, err
	}
	in.pointers[key] = pointer
	return pointer, nil
}

func evdevButton(button desktop.Button) uint32 {
	switch button {
	case desktop.ButtonRight:
		return evdevButtonRight
	case desktop.ButtonMiddle:
		return evdevButtonMiddle
	}
	return evdevButtonLeft
}

func (in *Input) Button(_ context.Context, button desktop.Button, down bool, _ int) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.do(func() error {
		pointer := in.current
		if !down {
			if held, ok := in.held[button]; ok {
				pointer = held
			}
		}
		if pointer == 0 {
			return errors.New("move the pointer before pressing a button")
		}
		state := uint32(0)
		if down {
			state = 1
			in.held[button] = pointer
		} else {
			delete(in.held, button)
		}
		if err := in.c.Send(pointer, pointerButton, new(wlwire.Message).Uint(in.now()).Uint(evdevButton(button)).Uint(state), -1); err != nil {
			return err
		}
		return in.c.Send(pointer, pointerFrame, nil, -1)
	})
}

func (in *Input) Scroll(_ context.Context, dx, dy int) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.do(func() error {
		if in.current == 0 {
			return errors.New("move the pointer before scrolling")
		}
		// Axis 0 is vertical and 1 horizontal; positive goes down and right.
		for axis, notches := range []int{dy, dx} {
			if notches == 0 {
				continue
			}
			if err := in.c.Send(in.current, pointerAxisSource, new(wlwire.Message).Uint(0), -1); err != nil {
				return err
			}
			m := new(wlwire.Message).Uint(in.now()).Uint(uint32(axis)).Fixed(float64(notches * notchValue)).Int(int32(notches))
			if err := in.c.Send(in.current, pointerAxisDiscrete, m, -1); err != nil {
				return err
			}
			if err := in.c.Send(in.current, pointerFrame, nil, -1); err != nil {
				return err
			}
		}
		return nil
	})
}

// uploadKeymap sends the keymap as it is now; the compositor hands it to
// the focused app with the next key.
func (in *Input) uploadKeymap() error {
	text := in.keys.text() + "\x00"
	fd, err := unix.MemfdCreate("openseal-keymap", unix.MFD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("make the keyboard's keymap: %w", err)
	}
	file := os.NewFile(uintptr(fd), "openseal-keymap")
	defer file.Close()
	if _, err := file.WriteString(text); err != nil {
		return fmt.Errorf("make the keyboard's keymap: %w", err)
	}
	// 1 is the XKB text format.
	return in.c.Send(in.keyboard, keyboardKeymap, new(wlwire.Message).Uint(1).Uint(uint32(len(text))), fd)
}

// strokeFor is how to type sym, mapping a spare keycode (and sending the
// grown keymap) when the keymap has no key for it.
func (in *Input) strokeFor(sym uint32, unshifted bool) (stroke, error) {
	if s, ok := in.keys.find(sym, unshifted); ok {
		return s, nil
	}
	s := in.keys.add(sym)
	if err := in.uploadKeymap(); err != nil {
		return stroke{}, err
	}
	// The app must have the keymap before the key that needs it.
	return s, in.roundtrip()
}

// sendKey presses or releases one keycode, and tells the compositor the
// modifiers it makes, which apps read alongside the key.
func (in *Input) sendKey(code uint32, down bool) error {
	state := uint32(0)
	if down {
		state = 1
		in.down[code] = true
	} else {
		delete(in.down, code)
	}
	if err := in.c.Send(in.keyboard, keyboardKey, new(wlwire.Message).Uint(in.now()).Uint(code).Uint(state), -1); err != nil {
		return err
	}
	bit, modifier := modifierBits[code]
	switch {
	case modifier && down:
		in.depressed |= bit
	case modifier:
		in.depressed &^= bit
	case code == codeCapsLock && down:
		in.locked ^= modLock
	default:
		return nil
	}
	return in.c.Send(in.keyboard, keyboardModifiers, new(wlwire.Message).Uint(in.depressed).Uint(0).Uint(in.locked).Uint(0), -1)
}

func (in *Input) Key(_ context.Context, key desktop.Key, down bool) error {
	sym, err := keysym.Of(key)
	if err != nil {
		return err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.do(func() error {
		// In a combination the modifiers are explicit: ctrl+a presses a,
		// never a hidden shift.
		s, err := in.strokeFor(sym, true)
		if err != nil {
			return err
		}
		return in.sendKey(s.code, down)
	})
}

func (in *Input) Type(ctx context.Context, text string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.do(func() error {
		for _, r := range text {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s, err := in.strokeFor(keysym.Rune(r), false)
			if err != nil {
				return err
			}
			if err := in.tap(s); err != nil {
				return err
			}
		}
		return nil
	})
}

// tap types one stroke, holding shift for it unless shift is held already.
func (in *Input) tap(s stroke) error {
	shift := s.shift && in.depressed&modShift == 0
	if shift {
		if err := in.sendKey(codeLeftShift, true); err != nil {
			return err
		}
	}
	if err := in.sendKey(s.code, true); err != nil {
		return err
	}
	if err := in.sendKey(s.code, false); err != nil {
		return err
	}
	if shift {
		return in.sendKey(codeLeftShift, false)
	}
	return nil
}
