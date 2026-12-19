//go:build windows

package windows

import (
	"slices"
	"testing"
)

func TestHandleRoundTrips(t *testing.T) {
	ref := handle(0x1a2b, []int32{42, 6789, -3})
	window, runtimeID, ok := parseHandle(ref)
	if !ok || window != 0x1a2b || !slices.Equal(runtimeID, []int32{42, 6789, -3}) {
		t.Fatalf("parseHandle(%q) = %x, %v, %v", ref, window, runtimeID, ok)
	}
	if handle(0, []int32{1}) != "" || handle(1, nil) != "" {
		t.Fatal("an element without a window or runtime id got a handle")
	}
	if _, _, ok := parseHandle("zz:1"); ok {
		t.Fatal("parseHandle took a handle Tree never makes")
	}
}
