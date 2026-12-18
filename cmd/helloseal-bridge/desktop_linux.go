package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/tesseract"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/wayland"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/wlrinput"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/x11"
)

// openDesktop opens the person's graphical session: Wayland, else X11.
// The bridge must see that session; its systemd --user service does once
// the desktop exports WAYLAND_DISPLAY or DISPLAY to the user manager, as
// GNOME and KDE do.
func openDesktop() (client.Desktop, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return openWayland()
	}
	if os.Getenv("DISPLAY") != "" {
		d, err := x11.Open()
		if err != nil {
			return client.Desktop{}, err
		}
		return client.Desktop{Screen: d, Input: d, Reader: d, Text: tesseract.Reader{}, Closer: d}, nil
	}
	return client.Desktop{}, errors.New("the bridge sees no graphical session on this computer (neither WAYLAND_DISPLAY nor DISPLAY is set); " +
		"log in to the desktop and start the bridge from it, or restart its service after logging in")
}

// openWayland sees the screen through the desktop portal and picks input
// by what the session offers: the portal's RemoteDesktop, else the
// compositor's virtual pointer and keyboard (the wlroots family), else
// none, which screen control reports as not supported.
func openWayland() (client.Desktop, error) {
	d, err := wayland.Open()
	if err != nil {
		return client.Desktop{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if d.RemoteDesktop(ctx) {
		return client.Desktop{Screen: d, Input: d, Reader: d, Text: tesseract.Reader{}, Closer: d}, nil
	}
	input, err := wlrinput.Open(d)
	if errors.Is(err, desktop.ErrUnsupported) {
		return client.Desktop{Screen: d, Reader: d, Text: tesseract.Reader{}, Closer: d}, nil
	}
	if err != nil {
		_ = d.Close()
		return client.Desktop{}, err
	}
	return client.Desktop{Screen: d, Input: input, Reader: d, Text: tesseract.Reader{}, Closer: closers{input, d}}, nil
}

// closers closes each in turn.
type closers []interface{ Close() error }

func (c closers) Close() error {
	var errs []error
	for _, closer := range c {
		errs = append(errs, closer.Close())
	}
	return errors.Join(errs...)
}
