//go:build linux

package wlrscreen

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/wlwire"
)

// Interfaces this package binds.
const (
	ifaceOutput     = "wl_output"
	ifaceShm        = "wl_shm"
	ifaceXDGOutputs = "zxdg_output_manager_v1"
	ifaceScreencopy = "zwlr_screencopy_manager_v1"
)

// Request and event opcodes, by interface.
const (
	displaySync, displayGetRegistry      = 0, 1
	displayError                         = 0
	registryBind                         = 0
	registryGlobal, registryGlobalRemove = 0, 1
	callbackDone                         = 0
	outputGeometry, outputMode           = 0, 1
	outputModeCurrent                    = 1
	xdgOutputsGet                        = 1
	xdgOutputPosition, xdgOutputSize     = 0, 1
	shmCreatePool                        = 0
	poolCreateBuffer, poolDestroy        = 0, 1
	bufferDestroy                        = 0
	screencopyCaptureOutput              = 0
	frameCopy, frameDestroy              = 0, 1
	frameBuffer, frameFlags              = 0, 1
	frameReady, frameFailed              = 2, 3
	frameFlagYInvert                     = 1
)

// Screen takes screenshots of a wlroots-family compositor. It implements
// the bridge's Screen, and is what wlrinput measures input against.
type Screen struct {
	mu sync.Mutex

	c        *wlwire.Conn
	registry uint32
	globals  map[uint32]global
	shm      uint32
	manager  uint32
	xdg      uint32
	outputs  []*output
	// changed is set when outputs appear, so the layout is read again.
	changed bool
}

type global struct {
	iface   string
	version uint32
}

// output is a bound monitor, its xdg-output and the buffer its frames are
// copied into, kept between shots.
type output struct {
	global    uint32
	id, xdg   uint32
	position  image.Point
	size      image.Point
	mode      image.Point
	transform int32
	buffer    *buffer
}

// buffer is a shared-memory wl_buffer of one size and format.
type buffer struct {
	pool, id      uint32
	fd            int
	data          []byte
	width, height int
	stride        int
	format        uint32
}

// Open connects to the compositor. It is also the probe: it fails with
// desktop.ErrUnsupported when the compositor offers no screencopy, as
// GNOME and KDE do not; the binary then takes screenshots through the
// desktop portal.
func Open() (*Screen, error) {
	s := &Screen{}
	if err := s.connect(); err != nil {
		return nil, err
	}
	return s, nil
}

// connect opens the connection, the first time and again after the
// compositor closed the last one.
func (s *Screen) connect() error {
	c, err := wlwire.Dial()
	if err != nil {
		return err
	}
	s.c, s.globals, s.outputs, s.shm, s.manager, s.xdg = c, map[uint32]global{}, nil, 0, 0, 0
	if err := s.setup(); err != nil {
		_ = c.Close()
		s.c = nil
		return err
	}
	return nil
}

func (s *Screen) setup() error {
	s.registry = s.c.NewID()
	if err := s.c.Send(1, displayGetRegistry, new(wlwire.Message).Uint(s.registry), -1); err != nil {
		return err
	}
	if err := s.roundtrip(); err != nil {
		return err
	}
	var shm, manager, xdg uint32
	for name, g := range s.globals {
		switch g.iface {
		case ifaceShm:
			shm = name
		case ifaceScreencopy:
			manager = name
		case ifaceXDGOutputs:
			xdg = name
		}
	}
	if shm == 0 || manager == 0 || xdg == 0 {
		return fmt.Errorf("%w (the Wayland compositor offers no screencopy)", desktop.ErrUnsupported)
	}
	var err error
	if s.shm, err = s.bind(shm, 1); err != nil {
		return err
	}
	// Version 1 hands out shared-memory buffers only, all this needs.
	if s.manager, err = s.bind(manager, 1); err != nil {
		return err
	}
	if s.xdg, err = s.bind(xdg, min(s.globals[xdg].version, 3)); err != nil {
		return err
	}
	for name, g := range s.globals {
		if g.iface == ifaceOutput {
			if err := s.addOutput(name); err != nil {
				return err
			}
		}
	}
	return s.sync()
}

func (s *Screen) bind(name, version uint32) (uint32, error) {
	id := s.c.NewID()
	m := new(wlwire.Message).Uint(name).String(s.globals[name].iface).Uint(version).Uint(id)
	return id, s.c.Send(s.registry, registryBind, m, -1)
}

func (s *Screen) addOutput(name uint32) error {
	id, err := s.bind(name, 1)
	if err != nil {
		return err
	}
	out := &output{global: name, id: id, xdg: s.c.NewID()}
	if err := s.c.Send(s.xdg, xdgOutputsGet, new(wlwire.Message).Uint(out.xdg).Uint(id), -1); err != nil {
		return err
	}
	s.outputs, s.changed = append(s.outputs, out), true
	return nil
}

func (s *Screen) removeOutput(name uint32) {
	for i, out := range s.outputs {
		if out.global == name {
			s.dropBuffer(out)
			s.outputs = append(s.outputs[:i], s.outputs[i+1:]...)
			return
		}
	}
}

// sync waits until the compositor has handled every request so far, and
// again while outputs it announced are still describing themselves.
func (s *Screen) sync() error {
	for {
		s.changed = false
		if err := s.roundtrip(); err != nil {
			return err
		}
		if !s.changed {
			return nil
		}
	}
}

func (s *Screen) roundtrip() error {
	callback := s.c.NewID()
	if err := s.c.Send(1, displaySync, new(wlwire.Message).Uint(callback), -1); err != nil {
		return err
	}
	for {
		e, err := s.c.Read()
		if err != nil {
			return err
		}
		if e.Object == callback && e.Opcode == callbackDone {
			return nil
		}
		if err := s.handle(e); err != nil {
			return err
		}
	}
}

// handle reads an event about the registry or an output.
func (s *Screen) handle(e wlwire.Event) error {
	a := &wlwire.Args{Body: e.Body}
	switch {
	case e.Object == 1 && e.Opcode == displayError:
		a.Uint()
		code := a.Uint()
		return wlwire.Lost{Err: fmt.Errorf("the Wayland compositor refused the screenshot (error %d: %s)", code, a.String())}
	case e.Object == s.registry && e.Opcode == registryGlobal:
		name, iface := a.Uint(), a.String()
		s.globals[name] = global{iface: iface, version: a.Uint()}
		if iface == ifaceOutput && s.xdg != 0 {
			return s.addOutput(name)
		}
	case e.Object == s.registry && e.Opcode == registryGlobalRemove:
		name := a.Uint()
		delete(s.globals, name)
		s.removeOutput(name)
	default:
		for _, out := range s.outputs {
			switch {
			case e.Object == out.id && e.Opcode == outputGeometry:
				// x, y, physical width and height, subpixel, make, model.
				for range 5 {
					a.Int()
				}
				_, _ = a.String(), a.String()
				out.transform = a.Int() & 7
			case e.Object == out.id && e.Opcode == outputMode:
				if a.Uint()&outputModeCurrent != 0 {
					out.mode = image.Pt(int(a.Int()), int(a.Int()))
				}
			case e.Object == out.xdg && e.Opcode == xdgOutputPosition:
				out.position = image.Pt(int(a.Int()), int(a.Int()))
			case e.Object == out.xdg && e.Opcode == xdgOutputSize:
				out.size = image.Pt(int(a.Int()), int(a.Int()))
			}
		}
	}
	return nil
}

// described is the outputs that have described themselves, with the
// layout they make.
func (s *Screen) described() ([]*output, composite) {
	outputs := make([]*output, 0, len(s.outputs))
	monitors := make([]monitor, 0, len(s.outputs))
	for _, out := range s.outputs {
		if out.size.X <= 0 || out.size.Y <= 0 {
			continue
		}
		pixels := out.mode
		if out.transform&1 == 1 {
			pixels = image.Pt(pixels.Y, pixels.X)
		}
		outputs = append(outputs, out)
		monitors = append(monitors, monitor{logical: image.Rectangle{Min: out.position, Max: out.position.Add(out.size)}, pixels: pixels})
	}
	return outputs, compose(monitors)
}

// live runs action on a live connection, reconnecting first when the
// compositor closed the last one; a failure of the connection drops it.
func (s *Screen) live(ctx context.Context, action func() error) error {
	if s.c == nil {
		if err := s.connect(); err != nil {
			return err
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	_ = s.c.SetDeadline(deadline)
	err := action()
	var gone wlwire.Lost
	if errors.As(err, &gone) {
		s.close()
		if ctx.Err() != nil {
			return fmt.Errorf("the screen did not answer in time: %w", ctx.Err())
		}
	}
	return err
}

// Displays is the whole layout as one display, at the densest monitor's
// pixels, as a portal screenshot shows it.
func (s *Screen) Displays(ctx context.Context) ([]desktop.Display, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var size image.Point
	err := s.live(ctx, func() error {
		// Monitors may have come or gone since the last shot.
		if err := s.sync(); err != nil {
			return err
		}
		outputs, layout := s.described()
		if len(outputs) == 0 {
			return errors.New("the Wayland compositor reports no monitor")
		}
		size = layout.size()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return []desktop.Display{{Bounds: image.Rectangle{Max: size}, Primary: true}}, nil
}

// FromLayout maps a rectangle of the compositor's layout (logical
// coordinates, as its IPC places windows) to the coordinates Displays
// gives, by the monitors as the last Displays or Capture saw them.
func (s *Screen) FromLayout(r image.Rectangle) image.Rectangle {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, layout := s.described()
	return layout.place(r)
}

// pending is one monitor's frame while the compositor fills it.
type pending struct {
	out     *output
	frame   uint32
	yInvert bool
	done    bool
}

// Capture takes a picture of area, in the coordinates Displays gives: it
// copies a frame of each monitor area touches, all at once, and puts the
// monitors' pixels where the layout has them. A size smaller than area
// is what the picture is shrunk to while the frames are read.
func (s *Screen) Capture(ctx context.Context, area image.Rectangle, size image.Point) (image.Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var picture *image.RGBA
	err := s.live(ctx, func() error {
		outputs, layout := s.described()
		place := layout.place
		picture = image.NewRGBA(area)
		if size.X > 0 && size.Y > 0 && size.X < area.Dx() && size.Y < area.Dy() {
			picture = image.NewRGBA(image.Rectangle{Max: size})
			place = func(r image.Rectangle) image.Rectangle { return shrink(layout.place(r), area, size) }
		}
		frames := map[uint32]*pending{}
		for _, out := range outputs {
			if !layout.place(image.Rectangle{Min: out.position, Max: out.position.Add(out.size)}).Overlaps(area) {
				continue
			}
			p := &pending{out: out, frame: s.c.NewID()}
			// overlay_cursor 0: the picture shows the screen, not the pointer.
			m := new(wlwire.Message).Uint(p.frame).Int(0).Uint(out.id)
			if err := s.c.Send(s.manager, screencopyCaptureOutput, m, -1); err != nil {
				return err
			}
			frames[p.frame] = p
		}
		if err := s.await(frames); err != nil {
			return err
		}
		for _, p := range frames {
			b := p.out.buffer
			f := frame{data: b.data, width: b.width, height: b.height, stride: b.stride, format: b.format, transform: p.out.transform, yInvert: p.yInvert}
			if err := f.draw(picture, place(image.Rectangle{Min: p.out.position, Max: p.out.position.Add(p.out.size)})); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return picture, nil
}

// shrink is r, a rectangle of the composite inside area, in a picture of
// area shrunk to size.
func shrink(r, area image.Rectangle, size image.Point) image.Rectangle {
	at := func(p image.Point) image.Point {
		return image.Pt(int(math.Round(float64(p.X-area.Min.X)*float64(size.X)/float64(area.Dx()))),
			int(math.Round(float64(p.Y-area.Min.Y)*float64(size.Y)/float64(area.Dy()))))
	}
	return image.Rectangle{Min: at(r.Min), Max: at(r.Max)}
}

// await handles events until every frame is copied, then lets the frames
// go; the buffers stay for the next shot.
func (s *Screen) await(frames map[uint32]*pending) error {
	defer func() {
		for id := range frames {
			_ = s.c.Send(id, frameDestroy, nil, -1)
		}
	}()
	left := len(frames)
	for left > 0 {
		e, err := s.c.Read()
		if err != nil {
			return err
		}
		p, ok := frames[e.Object]
		if !ok {
			if err := s.handle(e); err != nil {
				return err
			}
			continue
		}
		a := &wlwire.Args{Body: e.Body}
		switch e.Opcode {
		case frameBuffer:
			format, width, height, stride := a.Uint(), int(a.Uint()), int(a.Uint()), int(a.Uint())
			b, err := s.bufferFor(p.out, format, width, height, stride)
			if err != nil {
				return err
			}
			if err := s.c.Send(p.frame, frameCopy, new(wlwire.Message).Uint(b.id), -1); err != nil {
				return err
			}
		case frameFlags:
			p.yInvert = a.Uint()&frameFlagYInvert != 0
		case frameReady:
			if !p.done {
				p.done = true
				left--
			}
		case frameFailed:
			return errors.New("the Wayland compositor could not copy the screen (a monitor may be off or locked)")
		}
	}
	return nil
}

// bufferFor is a buffer of the frame's size and format for out: the last
// one when it still fits, else a new one.
func (s *Screen) bufferFor(out *output, format uint32, width, height, stride int) (*buffer, error) {
	if b := out.buffer; b != nil && b.format == format && b.width == width && b.height == height && b.stride == stride {
		return b, nil
	}
	if !supportedFormat(format) {
		return nil, fmt.Errorf("the compositor offers the screen only in a pixel format the bridge cannot read (%#x)", format)
	}
	if width <= 0 || height <= 0 || stride < width*4 {
		return nil, errors.New("the compositor offered a malformed screen buffer")
	}
	s.dropBuffer(out)
	size := stride * height
	fd, err := unix.MemfdCreate("openseal-screen", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("make a buffer for the screen: %w", err)
	}
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("make a buffer for the screen: %w", err)
	}
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("make a buffer for the screen: %w", err)
	}
	b := &buffer{pool: s.c.NewID(), fd: fd, data: data, width: width, height: height, stride: stride, format: format}
	out.buffer = b
	if err := s.c.Send(s.shm, shmCreatePool, new(wlwire.Message).Uint(b.pool).Int(int32(size)), fd); err != nil {
		return nil, err
	}
	b.id = s.c.NewID()
	m := new(wlwire.Message).Uint(b.id).Int(0).Int(int32(width)).Int(int32(height)).Int(int32(stride)).Uint(format)
	if err := s.c.Send(b.pool, poolCreateBuffer, m, -1); err != nil {
		return nil, err
	}
	return b, nil
}

// dropBuffer lets go of out's buffer.
func (s *Screen) dropBuffer(out *output) {
	b := out.buffer
	if b == nil {
		return
	}
	out.buffer = nil
	if s.c != nil {
		if b.id != 0 {
			_ = s.c.Send(b.id, bufferDestroy, nil, -1)
		}
		_ = s.c.Send(b.pool, poolDestroy, nil, -1)
	}
	_ = unix.Munmap(b.data)
	_ = unix.Close(b.fd)
}

// close drops the connection and every buffer; the next call connects
// again.
func (s *Screen) close() {
	for _, out := range s.outputs {
		s.dropBuffer(out)
	}
	if s.c != nil {
		_ = s.c.Close()
	}
	s.c, s.outputs = nil, nil
}

func (s *Screen) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.close()
	return nil
}
