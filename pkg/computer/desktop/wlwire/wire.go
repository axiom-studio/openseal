//go:build linux

package wlwire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Conn is a Wayland client connection: requests out, events in, objects
// numbered by the client from 2 (1 is wl_display).
type Conn struct {
	sock   *net.UnixConn
	in     *bufio.Reader
	nextID uint32
}

// Dial connects to the compositor named by WAYLAND_DISPLAY, a socket name
// in XDG_RUNTIME_DIR or an absolute path.
func Dial() (*Conn, error) {
	name := os.Getenv("WAYLAND_DISPLAY")
	if name == "" {
		name = "wayland-0"
	}
	path := name
	if !filepath.IsAbs(path) {
		runtime := os.Getenv("XDG_RUNTIME_DIR")
		if runtime == "" {
			return nil, errors.New("XDG_RUNTIME_DIR is not set, so the Wayland compositor's socket cannot be found")
		}
		path = filepath.Join(runtime, name)
	}
	sock, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("connect to the Wayland compositor: %w", err)
	}
	return &Conn{sock: sock, in: bufio.NewReader(sock), nextID: 2}, nil
}

func (c *Conn) Close() error { return c.sock.Close() }

// SetDeadline bounds the reads and writes that follow; one that runs past
// it fails as Lost, since a message may be cut off.
func (c *Conn) SetDeadline(t time.Time) error { return c.sock.SetDeadline(t) }

// Lost is a failure of the connection itself, after which it is of no
// more use: a read or write failed, or the compositor sent a protocol
// error, which it follows by closing the connection.
type Lost struct{ Err error }

func (l Lost) Error() string { return l.Err.Error() }

func (l Lost) Unwrap() error { return l.Err }

func (c *Conn) NewID() uint32 {
	id := c.nextID
	c.nextID++
	return id
}

// Message builds one request's arguments.
type Message struct{ body []byte }

func (m *Message) Uint(v uint32) *Message {
	m.body = binary.LittleEndian.AppendUint32(m.body, v)
	return m
}

func (m *Message) Int(v int32) *Message { return m.Uint(uint32(v)) }

// Fixed is Wayland's 24.8 fixed-point number.
func (m *Message) Fixed(v float64) *Message { return m.Int(int32(math.Round(v * 256))) }

func (m *Message) String(s string) *Message {
	m.Uint(uint32(len(s) + 1))
	m.body = append(m.body, s...)
	m.body = append(m.body, 0)
	for len(m.body)%4 != 0 {
		m.body = append(m.body, 0)
	}
	return m
}

// Send writes request opcode on object, with fd passed alongside when it
// is not negative.
func (c *Conn) Send(object uint32, opcode uint16, m *Message, fd int) error {
	var body []byte
	if m != nil {
		body = m.body
	}
	packet := make([]byte, 8, 8+len(body))
	binary.LittleEndian.PutUint32(packet, object)
	binary.LittleEndian.PutUint32(packet[4:], uint32(8+len(body))<<16|uint32(opcode))
	packet = append(packet, body...)
	var oob []byte
	if fd >= 0 {
		oob = syscall.UnixRights(fd)
	}
	if _, _, err := c.sock.WriteMsgUnix(packet, oob, nil); err != nil {
		return Lost{Err: fmt.Errorf("write to the Wayland compositor: %w", err)}
	}
	return nil
}

// Event is one event read from the compositor.
type Event struct {
	Object uint32
	Opcode uint16
	Body   []byte
}

// Read reads the next event.
func (c *Conn) Read() (Event, error) {
	var header [8]byte
	if _, err := io.ReadFull(c.in, header[:]); err != nil {
		return Event{}, Lost{Err: fmt.Errorf("read from the Wayland compositor: %w", err)}
	}
	word := binary.LittleEndian.Uint32(header[4:])
	size := int(word >> 16)
	if size < 8 {
		return Event{}, Lost{Err: errors.New("the Wayland compositor sent a malformed message")}
	}
	body := make([]byte, size-8)
	if _, err := io.ReadFull(c.in, body); err != nil {
		return Event{}, Lost{Err: fmt.Errorf("read from the Wayland compositor: %w", err)}
	}
	return Event{Object: binary.LittleEndian.Uint32(header[:4]), Opcode: uint16(word), Body: body}, nil
}

// Args reads an event's arguments in order; a short body reads as zeros.
type Args struct{ Body []byte }

func (a *Args) Uint() uint32 {
	if len(a.Body) < 4 {
		a.Body = nil
		return 0
	}
	v := binary.LittleEndian.Uint32(a.Body)
	a.Body = a.Body[4:]
	return v
}

func (a *Args) Int() int32 { return int32(a.Uint()) }

func (a *Args) String() string {
	n := int(a.Uint())
	padded := (n + 3) &^ 3
	if n == 0 || padded > len(a.Body) {
		a.Body = nil
		return ""
	}
	s := string(a.Body[:n-1])
	a.Body = a.Body[padded:]
	return s
}
