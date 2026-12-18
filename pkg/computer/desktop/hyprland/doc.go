// Package hyprland places windows on a Hyprland desktop for the
// accessibility tree. On Wayland an app never learns where its windows
// are, so AT-SPI can say where an element is only within its window;
// Hyprland's IPC socket says where each window is in the layout, and
// Reader adds the two up, so elements can be clicked by name there too.
package hyprland
