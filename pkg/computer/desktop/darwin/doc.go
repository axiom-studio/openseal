// Package darwin sees and drives a Mac for the bridge: ScreenCaptureKit
// captures (macOS 14 or later), already scaled to the screenshot's size,
// CGEvent posts input and the AX API reads the tree. It needs cgo,
// and Screen Recording and Accessibility permission; without cgo, Open
// says screen control is not supported.
package darwin
