// Package darwin sees and drives a Mac for the bridge: kbinani/screenshot
// captures (ScreenCaptureKit when built for macOS 14.4 or later, CoreGraphics
// before), CGEvent posts input and the AX API reads the tree. It needs cgo,
// and Screen Recording and Accessibility permission; without cgo, Open
// says screen control is not supported.
package darwin
