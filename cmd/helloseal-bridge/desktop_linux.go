package main

import (
	"errors"
	"os"

	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/wayland"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/x11"
)

// openDesktop opens the person's graphical session: Wayland through the
// desktop portals, else X11. The bridge must see that session; its systemd
// --user service does once the desktop exports WAYLAND_DISPLAY or DISPLAY
// to the user manager, as GNOME and KDE do.
func openDesktop() (client.Desktop, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		d, err := wayland.Open()
		if err != nil {
			return client.Desktop{}, err
		}
		return client.Desktop{Screen: d, Input: d, Reader: d, Closer: d}, nil
	}
	if os.Getenv("DISPLAY") != "" {
		d, err := x11.Open()
		if err != nil {
			return client.Desktop{}, err
		}
		return client.Desktop{Screen: d, Input: d, Reader: d, Closer: d}, nil
	}
	return client.Desktop{}, errors.New("the bridge sees no graphical session on this computer (neither WAYLAND_DISPLAY nor DISPLAY is set); " +
		"log in to the desktop and start the bridge from it, or restart its service after logging in")
}
