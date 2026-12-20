//go:build windows

package windows

import (
	"context"
	"fmt"
	"image"
	"unsafe"
)

var procGetCursorPos = user32.NewProc("GetCursorPos")

// Position is where the person's pointer is (client.Cursor).
func (d *Desktop) Position(context.Context) (image.Point, error) {
	var at struct{ X, Y int32 }
	if ok, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&at))); ok == 0 {
		return image.Point{}, fmt.Errorf("ask Windows where the pointer is: %v", err)
	}
	return image.Pt(int(at.X), int(at.Y)), nil
}
