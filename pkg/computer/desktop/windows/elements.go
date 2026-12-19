//go:build windows

package windows

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	winapi "golang.org/x/sys/windows"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// elementTimeout bounds finding an element again and acting on it.
const elementTimeout = 5 * time.Second

var (
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procSafeArrayCreateVector = oleaut32.NewProc("SafeArrayCreateVector")
	procSafeArrayPutElement   = oleaut32.NewProc("SafeArrayPutElement")
	procSysAllocString        = oleaut32.NewProc("SysAllocString")
	procSysFreeString         = oleaut32.NewProc("SysFreeString")
)

// Method slots used here (UIAutomationClient.h), after IUnknown's three.
const (
	automationCreatePropertyCondition = 23

	elementSetFocus          = 3
	elementFindFirst         = 5
	elementGetCurrentPattern = 16

	invokeInvoke                 = 3
	toggleToggle                 = 3
	selectionItemSelect          = 3
	expandCollapseExpand         = 3
	expandCollapseCollapse       = 4
	expandCollapseState          = 5
	legacyDoDefaultAction        = 4
	valueSetValue                = 3
	valueGetCurrentValue         = 4
	valueGetCurrentIsReadOnly    = 5
	expandCollapseStateCollapsed = 0
)

// Control pattern ids.
const (
	patternInvoke            = 10000
	patternValue             = 10002
	patternExpandCollapse    = 10005
	patternSelectionItem     = 10010
	patternToggle            = 10015
	patternLegacyIAccessible = 10018
)

// Position is where the person's pointer is (client.Cursor).
func (d *Desktop) Position(context.Context) (image.Point, error) {
	var at struct{ X, Y int32 }
	if ok, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&at))); ok == 0 {
		return image.Point{}, fmt.Errorf("ask Windows where the pointer is: %v", err)
	}
	return image.Pt(int(at.X), int(at.Y)), nil
}

// handle is a node's Ref: its top-level window and its runtime id, ""
// when either is unknown.
func handle(window uintptr, runtimeID []int32) string {
	if window == 0 || len(runtimeID) == 0 {
		return ""
	}
	parts := make([]string, len(runtimeID))
	for i, part := range runtimeID {
		parts[i] = strconv.FormatInt(int64(part), 10)
	}
	return strconv.FormatUint(uint64(window), 16) + ":" + strings.Join(parts, ".")
}

func parseHandle(ref string) (uintptr, []int32, bool) {
	window, ids, ok := strings.Cut(ref, ":")
	if !ok {
		return 0, nil, false
	}
	hwnd, err := strconv.ParseUint(window, 16, 64)
	if err != nil || hwnd == 0 {
		return 0, nil, false
	}
	var runtimeID []int32
	for _, part := range strings.Split(ids, ".") {
		id, err := strconv.ParseInt(part, 10, 32)
		if err != nil {
			return 0, nil, false
		}
		runtimeID = append(runtimeID, int32(id))
	}
	return uintptr(hwnd), runtimeID, true
}

func noAction(what string) error { return fmt.Errorf("%w: %s", desktop.ErrNoAction, what) }

// withElement finds node's element again, from its window, and runs act on
// it on a thread initialized for COM, as reading the tree does.
func withElement(ctx context.Context, node desktop.Node, act func(element *object) error) error {
	window, runtimeID, ok := parseHandle(node.Ref)
	if !ok {
		return noAction("it has no UI Automation handle")
	}
	// CreatePropertyCondition takes a VARIANT by value, which the 64-bit
	// calling conventions pass as a pointer; 32-bit ones would spread it
	// over the stack.
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return noAction("acting on elements needs 64-bit Windows")
	}
	ctx, cancel := context.WithTimeout(ctx, elementTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := winapi.CoInitializeEx(0, winapi.COINIT_MULTITHREADED); err != nil && !errors.Is(err, syscall.Errno(1)) {
			done <- fmt.Errorf("start COM for UI Automation: %w", err)
			return
		}
		defer winapi.CoUninitialize()
		done <- findAndAct(window, runtimeID, act)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the element didn't answer within %s", elementTimeout)
	}
}

func findAndAct(window uintptr, runtimeID []int32, act func(element *object) error) error {
	automation, err := newAutomation()
	if err != nil {
		return err
	}
	defer automation.release()
	var root *object
	if err := automation.call(automationElementFromHandle, window, uintptr(unsafe.Pointer(&root))); err != nil || root == nil {
		return noAction("its window is gone")
	}
	defer root.release()
	ids, _, _ := procSafeArrayCreateVector.Call(vtI4, 0, uintptr(len(runtimeID)))
	if ids == 0 {
		return errors.New("UI Automation: out of memory")
	}
	value := variant{vt: vtI4Array}
	value.data[0] = ids
	defer procVariantClear.Call(uintptr(unsafe.Pointer(&value)))
	for i := range runtimeID {
		index := int32(i)
		if r, _, _ := procSafeArrayPutElement.Call(ids, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&runtimeID[i]))); int32(r) < 0 {
			return fmt.Errorf("find the element: HRESULT 0x%08x", uint32(r))
		}
	}
	var condition *object
	if err := automation.call(automationCreatePropertyCondition, propRuntimeID, uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Pointer(&condition))); err != nil || condition == nil {
		return fmt.Errorf("find the element: %v", err)
	}
	defer condition.release()
	var element *object
	if err := root.call(elementFindFirst, scopeSubtree, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&element))); err != nil || element == nil {
		return noAction("it is gone")
	}
	defer element.release()
	return act(element)
}

// pattern is element's control pattern id, nil when it has none.
func pattern(element *object, id uintptr) *object {
	var p *object
	if element.call(elementGetCurrentPattern, id, uintptr(unsafe.Pointer(&p))) != nil {
		return nil
	}
	return p
}

// Elements acts on the elements Tree returns through UI Automation,
// without the pointer (client.Elements).
type Elements struct{}

// Press runs what a click does: Invoke, else Toggle, else selecting,
// else expanding or collapsing, else the legacy default action.
func (Elements) Press(ctx context.Context, node desktop.Node) error {
	return withElement(ctx, node, func(element *object) error {
		for _, try := range []func(*object) (bool, error){invoke, toggle, selectItem, expandOrCollapse, defaultAction} {
			if done, err := try(element); done || err != nil {
				return err
			}
		}
		return noAction("it has no action a click runs")
	})
}

// with runs f on element's pattern id; done is false when it has none.
func with(element *object, id uintptr, f func(p *object) error) (bool, error) {
	p := pattern(element, id)
	if p == nil {
		return false, nil
	}
	defer p.release()
	return true, f(p)
}

func invoke(element *object) (bool, error) {
	return with(element, patternInvoke, func(p *object) error { return p.call(invokeInvoke) })
}

func toggle(element *object) (bool, error) {
	return with(element, patternToggle, func(p *object) error { return p.call(toggleToggle) })
}

func selectItem(element *object) (bool, error) {
	return with(element, patternSelectionItem, func(p *object) error { return p.call(selectionItemSelect) })
}

func expandOrCollapse(element *object) (bool, error) {
	return with(element, patternExpandCollapse, func(p *object) error {
		var state int32
		if err := p.call(expandCollapseState, uintptr(unsafe.Pointer(&state))); err != nil {
			return err
		}
		if state == expandCollapseStateCollapsed {
			return p.call(expandCollapseExpand)
		}
		return p.call(expandCollapseCollapse)
	})
}

func defaultAction(element *object) (bool, error) {
	return with(element, patternLegacyIAccessible, func(p *object) error { return p.call(legacyDoDefaultAction) })
}

// Focus gives the element the keyboard focus.
func (Elements) Focus(ctx context.Context, node desktop.Node) error {
	return withElement(ctx, node, func(element *object) error {
		if element.call(elementSetFocus) != nil {
			return noAction("it can't take the focus")
		}
		return nil
	})
}

// Insert adds text at the end of the element's value (its Value
// pattern), as typing into a field clicked at its end would.
func (Elements) Insert(ctx context.Context, node desktop.Node, text string) error {
	return withElement(ctx, node, func(element *object) error {
		done, err := with(element, patternValue, func(p *object) error {
			var readOnly int32
			if p.call(valueGetCurrentIsReadOnly, uintptr(unsafe.Pointer(&readOnly))) != nil || readOnly != 0 {
				return noAction("its value is read-only")
			}
			var current *uint16
			if err := p.call(valueGetCurrentValue, uintptr(unsafe.Pointer(&current))); err != nil {
				return noAction("its value can't be read")
			}
			before := ""
			if current != nil {
				before = winapi.UTF16PtrToString(current)
				procSysFreeString.Call(uintptr(unsafe.Pointer(current)))
			}
			value, err := winapi.UTF16PtrFromString(before + text)
			if err != nil {
				return noAction("the text holds a NUL")
			}
			bstr, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(value)))
			if bstr == 0 {
				return errors.New("UI Automation: out of memory")
			}
			defer procSysFreeString.Call(bstr)
			if p.call(valueSetValue, bstr) != nil {
				return noAction("it refused the text")
			}
			return nil
		})
		if !done && err == nil {
			return noAction("it takes no text")
		}
		return err
	})
}
