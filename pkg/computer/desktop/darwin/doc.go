// Package darwin sees and drives a Mac for the bridge: ScreenCaptureKit
// captures (macOS 14 or later), already scaled to the screenshot's size,
// and CGEvent posts input. It needs cgo, and Screen Recording and
// Accessibility permission (macOS's permission for posting input); without
// cgo, Open says screen control is not supported.
package darwin
