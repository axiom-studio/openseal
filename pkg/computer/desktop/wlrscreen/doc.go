// Package wlrscreen takes screenshots on a wlroots-family Wayland
// compositor (Hyprland, Sway, river, labwc, Wayfire and others) through
// zwlr_screencopy_manager_v1 into shared-memory buffers, in pure Go over
// pkg/computer/desktop/wlwire. It keeps the connection, the outputs and
// the buffers open between shots, so a screenshot costs one frame of the
// compositor and a pixel conversion instead of a portal request, an
// encoded file and a decode.
//
// Like a portal screenshot, it shows the whole layout as one display:
// every monitor at its logical position, scaled to the densest monitor's
// pixels. wlrinput maps the same screen coordinates onto the monitors.
package wlrscreen
