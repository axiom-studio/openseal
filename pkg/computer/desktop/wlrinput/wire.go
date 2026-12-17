//go:build linux

package wlrinput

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
)

// conn is a Wayland client connection: requests out, events in, objects
// numbered by the client from 2 (1 is wl_display).
type conn struct {
	sock   *net.UnixConn
	in     *bufio.Reader
	nextID uint32
}

// dial connects to the compositor named by WAYLAND_DISPLAY, a socket name
// in XDG_RUNTIME_DIR or an absolute path.
func dial() (*conn, error) {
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
	return &conn{sock: sock, in: bufio.NewReader(sock), nextID: 2}, nil
}

func (c *conn) close() error { return c.sock.Close() }

// lost is a failure of the connection itself, after which it is of no
// more use: a read or write failed, or the compositor sent a protocol
// error, which it follows by closing the connection.
type lost struct{ error }

func (l lost) Unwrap() error { return l.error }

func (c *conn) newID() uint32 {
	id := c.nextID
	c.nextID++
	return id
}

// message builds one request's arguments.
type message struct{ body []byte }

func (m *message) uint(v uint32) *message {
	m.body = binary.LittleEndian.AppendUint32(m.body, v)
	return m
}

func (m *message) int(v int32) *message { return m.uint(uint32(v)) }

// fixed is Wayland's 24.8 fixed-point number.
func (m *message) fixed(v float64) *message { return m.int(int32(math.Round(v * 256))) }

func (m *message) string(s string) *message {
	m.uint(uint32(len(s) + 1))
	m.body = append(m.body, s...)
	m.body = append(m.body, 0)
	for len(m.body)%4 != 0 {
		m.body = append(m.body, 0)
	}
	return m
}

// send writes request opcode on object, with fd passed alongside when it
// is not negative.
func (c *conn) send(object uint32, opcode uint16, m *message, fd int) error {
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
		return lost{fmt.Errorf("write to the Wayland compositor: %w", err)}
	}
	return nil
}

// event is one event read from the compositor.
type event struct {
	object uint32
	opcode uint16
	body   []byte
}

func (c *conn) read() (event, error) {
	var header [8]byte
	if _, err := io.ReadFull(c.in, header[:]); err != nil {
		return event{}, lost{fmt.Errorf("read from the Wayland compositor: %w", err)}
	}
	word := binary.LittleEndian.Uint32(header[4:])
	size := int(word >> 16)
	if size < 8 {
		return event{}, lost{errors.New("the Wayland compositor sent a malformed message")}
	}
	body := make([]byte, size-8)
	if _, err := io.ReadFull(c.in, body); err != nil {
		return event{}, lost{fmt.Errorf("read from the Wayland compositor: %w", err)}
	}
	return event{object: binary.LittleEndian.Uint32(header[:4]), opcode: uint16(word), body: body}, nil
}

// args reads an event's arguments in order; a short body reads as zeros.
type args struct{ body []byte }

func (a *args) uint() uint32 {
	if len(a.body) < 4 {
		a.body = nil
		return 0
	}
	v := binary.LittleEndian.Uint32(a.body)
	a.body = a.body[4:]
	return v
}

func (a *args) int() int32 { return int32(a.uint()) }

func (a *args) string() string {
	n := int(a.uint())
	padded := (n + 3) &^ 3
	if n == 0 || padded > len(a.body) {
		a.body = nil
		return ""
	}
	s := string(a.body[:n-1])
	a.body = a.body[padded:]
	return s
}
