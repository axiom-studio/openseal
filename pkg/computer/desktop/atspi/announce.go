package atspi

import (
	"context"
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"
)

// The at-spi bus launcher's org.a11y.Status IsEnabled is how a session says
// assistive technology is in use. Toolkits read it to decide whether to
// build an accessibility tree at all: Chromium, and so Chrome and every
// Electron app, checks it once as it starts
// (ui/accessibility/platform/atk_util_auralinux.cc,
// ShouldEnableAccessibility: the ACCESSIBILITY_ENABLED and
// GNOME_ACCESSIBILITY variables, then IsEnabled, then GSettings
// org.gnome.desktop.interface toolkit-accessibility) and exposes nothing
// when it is off. GTK 3 always exposes its tree; Qt follows IsEnabled as
// it changes.
const (
	busName        = "org.a11y.Bus"
	busPath        = "/org/a11y/bus"
	statusIface    = "org.a11y.Status"
	statusEnabled  = "IsEnabled"
	propertiesGet  = "org.freedesktop.DBus.Properties.Get"
	propertiesSet  = "org.freedesktop.DBus.Properties.Set"
	announceTarget = busName + " " + busPath + " " + statusIface + "." + statusEnabled
)

// Announcement is accessibility turned on for the session while the bridge
// uses the screen, so apps started from then on expose their trees.
//
// The launcher keeps IsEnabled in GSettings (toolkit-accessibility) when
// that schema is installed, so the change would outlive the bridge. Close
// therefore turns it off again, but only when Announce turned it on: a
// person who had it on keeps it on.
type Announcement struct {
	mu       sync.Mutex
	conn     *dbus.Conn
	turnedOn bool
}

// Announce turns org.a11y.Status IsEnabled on when it is off. An error
// means the session has no accessibility bus (at-spi2-core is missing) or
// refused the change; reading the tree then fails with its own reason.
func Announce(ctx context.Context) (*Announcement, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect to the session bus: %w", err)
	}
	status := conn.Object(busName, busPath)
	var enabled bool
	if err := status.CallWithContext(ctx, propertiesGet, 0, statusIface, statusEnabled).Store(&enabled); err != nil {
		conn.Close()
		return nil, fmt.Errorf("read %s: %w", announceTarget, err)
	}
	a := &Announcement{conn: conn}
	if enabled {
		return a, nil
	}
	if err := status.CallWithContext(ctx, propertiesSet, 0, statusIface, statusEnabled, dbus.MakeVariant(true)).Err; err != nil {
		conn.Close()
		return nil, fmt.Errorf("turn on %s: %w", announceTarget, err)
	}
	a.turnedOn = true
	return a, nil
}

// Close turns accessibility off again when Announce turned it on.
func (a *Announcement) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn == nil {
		return nil
	}
	var err error
	if a.turnedOn {
		err = a.conn.Object(busName, busPath).Call(propertiesSet, 0, statusIface, statusEnabled, dbus.MakeVariant(false)).Err
		a.turnedOn = false
	}
	closeErr := a.conn.Close()
	a.conn = nil
	if err != nil {
		return fmt.Errorf("turn off %s: %w", announceTarget, err)
	}
	return closeErr
}
