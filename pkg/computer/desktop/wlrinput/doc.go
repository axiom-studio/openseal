// Package wlrinput drives the pointer and keyboard of a wlroots-family
// Wayland compositor (Sway, Hyprland, river, labwc, Wayfire and others)
// through its virtual input protocols: zwlr_virtual_pointer_manager_v1 for
// the pointer and zwp_virtual_keyboard_manager_v1 for the keyboard. It is
// for compositors whose desktop portal has no RemoteDesktop, and needs no
// approval from the person: the compositor trusts its own clients.
//
// It speaks the Wayland wire protocol itself over the compositor's socket,
// in pure Go (pkg/computer/desktop/wlwire): the handful of requests and events it uses do not warrant
// libwayland-client and cgo, or a generated binding of every protocol.
package wlrinput
