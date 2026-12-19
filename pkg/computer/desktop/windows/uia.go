//go:build windows

package windows

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	winapi "golang.org/x/sys/windows"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// uiaTimeout bounds one read of the tree. An app that stops answering
// holds its read until UI Automation gives up on it; the bridge stops
// waiting first.
const uiaTimeout = 20 * time.Second

// maxDepth bounds how deep the walk goes, against a tree that loops.
const maxDepth = 64

var (
	ole32    = winapi.NewLazySystemDLL("ole32.dll")
	oleaut32 = winapi.NewLazySystemDLL("oleaut32.dll")

	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procVariantClear     = oleaut32.NewProc("VariantClear")
)

// UI Automation's COM class and interface (UIAutomationClient.h).
const (
	clsidCUIAutomation = "{FF48DBA4-60EF-4201-AA87-54103EEF594E}"
	iidIUIAutomation   = "{30CBE57D-D9D0-452A-AB13-7AC5AC4825EE}"
)

// Method slots in the vtables used here, after IUnknown's QueryInterface
// (0), AddRef (1) and Release (2).
const (
	automationGetRootElement     = 5
	automationElementFromHandle  = 6
	automationCreateCacheRequest = 20

	elementBuildUpdatedCache      = 9
	elementGetCachedPropertyValue = 12
	elementGetCachedChildren      = 19

	cacheRequestAddProperty  = 3
	cacheRequestPutTreeScope = 7

	elementArrayLength     = 3
	elementArrayGetElement = 4
)

// Tree scopes of a cache request.
const (
	scopeElement  = 0x1
	scopeChildren = 0x2
	scopeSubtree  = 0x7
)

// The properties read, by UIA property id.
const (
	propRuntimeID         = 30000
	propBoundingRectangle = 30001
	propProcessID         = 30002
	propControlType       = 30003
	propName              = 30005
	propHasKeyboardFocus  = 30008
	propIsEnabled         = 30010
	propIsPassword        = 30019
	propNativeWindow      = 30020
	propIsOffscreen       = 30022
	propValueValue        = 30045
)

var cachedProperties = []int32{propRuntimeID, propBoundingRectangle, propProcessID, propControlType, propName,
	propHasKeyboardFocus, propIsEnabled, propIsPassword, propIsOffscreen, propValueValue, propNativeWindow}

// controlTypes are the names of UIA's control type ids from 50000 on, as
// .NET's ControlType.ProgrammaticName gives them without its prefix.
var controlTypes = []string{"Button", "Calendar", "CheckBox", "ComboBox", "Edit", "Hyperlink", "Image", "ListItem",
	"List", "Menu", "MenuBar", "MenuItem", "ProgressBar", "RadioButton", "ScrollBar", "Slider", "Spinner",
	"StatusBar", "Tab", "TabItem", "Text", "ToolBar", "ToolTip", "Tree", "TreeItem", "Custom", "Group", "Thumb",
	"DataGrid", "DataItem", "Document", "SplitButton", "Window", "Pane", "Header", "HeaderItem", "Table",
	"TitleBar", "Separator", "SemanticZoom", "AppBar"}

// object is a COM interface pointer: its first word points to the
// vtable.
type object struct {
	vtable *[128]uintptr
}

// call calls the method in slot of o's vtable and returns its HRESULT.
func (o *object) call(slot int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vtable[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(r) < 0 {
		return fmt.Errorf("UI Automation failed: HRESULT 0x%08x", uint32(r))
	}
	return nil
}

func (o *object) release() {
	if o != nil {
		syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o)))
	}
}

// variant is a VARIANT: its type, then a union as large as two pointers.
type variant struct {
	vt   uint16
	_    [3]uint16
	data [2]uintptr
}

const (
	vtI4        = 3
	vtBSTR      = 8
	vtBool      = 11
	vtR8Array   = 0x2005 // VT_ARRAY | VT_R8
	vtI4Array   = 0x2003 // VT_ARRAY | VT_I4
	variantTrue = -1
)

// safeArray is a SAFEARRAY of one dimension.
type safeArray struct {
	dims        uint16
	features    uint16
	elementSize uint32
	locks       uint32
	data        unsafe.Pointer
	count       uint32
	lower       int32
}

// cached is one element's cached properties.
type cached struct {
	name, value         string
	role                string
	pid                 uint32
	bounds              image.Rectangle
	focused, enabled    bool
	password, offscreen bool
	// runtimeID identifies the element while it exists; window is the
	// native window it is, 0 for most elements.
	runtimeID []int32
	window    uintptr
}

func readUIAutomation(ctx context.Context, window uintptr, screen bool, maxNodes int) (desktop.Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, uiaTimeout)
	defer cancel()
	type result struct {
		tree desktop.Tree
		err  error
	}
	done := make(chan result, 1)
	// COM objects live on the thread that made them: one locked thread
	// for the whole read, left to finish on its own if it outlasts ctx.
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		tree, err := walkUIAutomation(window, screen, maxNodes)
		done <- result{tree, err}
	}()
	select {
	case r := <-done:
		return r.tree, r.err
	case <-ctx.Done():
		return desktop.Tree{}, fmt.Errorf("reading the screen took longer than %s; read the focused window, or fewer nodes", uiaTimeout)
	}
}

// walkUIAutomation reads the tree on the calling thread, which it
// initializes for COM.
func walkUIAutomation(window uintptr, screen bool, maxNodes int) (desktop.Tree, error) {
	// S_FALSE (1) is COM already initialized on this thread, as wanted.
	if err := winapi.CoInitializeEx(0, winapi.COINIT_MULTITHREADED); err != nil && !errors.Is(err, syscall.Errno(1)) {
		return desktop.Tree{}, fmt.Errorf("start COM for UI Automation: %w", err)
	}
	defer winapi.CoUninitialize()
	automation, err := newAutomation()
	if err != nil {
		return desktop.Tree{}, err
	}
	defer automation.release()
	subtree, err := cacheRequest(automation, scopeSubtree)
	if err != nil {
		return desktop.Tree{}, err
	}
	defer subtree.release()
	w := walker{subtree: subtree, max: maxNodes}
	var root *object
	if screen {
		if err := automation.call(automationGetRootElement, uintptr(unsafe.Pointer(&root))); err != nil || root == nil {
			return desktop.Tree{}, fmt.Errorf("read the desktop with UI Automation: %v", err)
		}
		defer root.release()
		children, err := cacheRequest(automation, scopeElement|scopeChildren)
		if err != nil {
			return desktop.Tree{}, err
		}
		defer children.release()
		err = w.screen(root, children)
		return w.tree, err
	}
	if err := automation.call(automationElementFromHandle, window, uintptr(unsafe.Pointer(&root))); err != nil || root == nil {
		return desktop.Tree{}, fmt.Errorf("read the focused window with UI Automation: %v", err)
	}
	defer root.release()
	err = w.window(root)
	return w.tree, err
}

func newAutomation() (*object, error) {
	clsid, err := winapi.GUIDFromString(clsidCUIAutomation)
	if err != nil {
		return nil, err
	}
	iid, err := winapi.GUIDFromString(iidIUIAutomation)
	if err != nil {
		return nil, err
	}
	var automation *object
	const clsctxInprocServer = 0x1
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&automation)))
	if int32(r) < 0 || automation == nil {
		return nil, fmt.Errorf("start UI Automation: HRESULT 0x%08x", uint32(r))
	}
	return automation, nil
}

// cacheRequest asks for the read properties of the elements in scope.
func cacheRequest(automation *object, scope uintptr) (*object, error) {
	var request *object
	if err := automation.call(automationCreateCacheRequest, uintptr(unsafe.Pointer(&request))); err != nil || request == nil {
		return nil, fmt.Errorf("start a UI Automation read: %v", err)
	}
	for _, property := range cachedProperties {
		if err := request.call(cacheRequestAddProperty, uintptr(property)); err != nil {
			request.release()
			return nil, err
		}
	}
	if err := request.call(cacheRequestPutTreeScope, scope); err != nil {
		request.release()
		return nil, err
	}
	return request, nil
}

// walker reads elements into tree, in tree order, at most max nodes. The
// control view, a cache request's default, leaves out what only lays
// others out.
type walker struct {
	subtree *object
	max     int
	tree    desktop.Tree
	added   int
	// top is the top-level window being walked, which a node's Ref names
	// so it is found again from there.
	top uintptr
}

// window reads root and everything under it in one round trip.
func (w *walker) window(root *object) error {
	var updated *object
	if err := root.call(elementBuildUpdatedCache, uintptr(unsafe.Pointer(w.subtree)), uintptr(unsafe.Pointer(&updated))); err != nil || updated == nil {
		return fmt.Errorf("read the window with UI Automation: %v", err)
	}
	defer updated.release()
	props := properties(updated)
	w.tree.Window = props.name
	w.tree.App = processName(props.pid)
	w.top = props.window
	w.walk(updated, props, 0)
	return nil
}

// screen reads the desktop and then each top-level window, one round trip
// each, until the nodes run out.
func (w *walker) screen(root, children *object) error {
	var desk *object
	if err := root.call(elementBuildUpdatedCache, uintptr(unsafe.Pointer(children)), uintptr(unsafe.Pointer(&desk))); err != nil || desk == nil {
		return fmt.Errorf("read the desktop with UI Automation: %v", err)
	}
	defer desk.release()
	props := properties(desk)
	w.tree.Window = props.name
	w.tree.App = processName(props.pid)
	w.add(props, 0)
	each(desk, func(top *object) bool {
		if w.tree.Truncated {
			return false
		}
		var window *object
		if top.call(elementBuildUpdatedCache, uintptr(unsafe.Pointer(w.subtree)), uintptr(unsafe.Pointer(&window))) != nil || window == nil {
			// A window that closed or stopped answering is left out.
			return true
		}
		defer window.release()
		props := properties(window)
		w.top = props.window
		w.walk(window, props, 1)
		return true
	})
	return nil
}

// walk adds element, whose properties are props, and its cached
// subtree.
func (w *walker) walk(element *object, props cached, depth int) {
	if w.tree.Truncated || depth > maxDepth || (props.offscreen && depth > 0) {
		return
	}
	w.add(props, depth)
	each(element, func(child *object) bool {
		w.walk(child, properties(child), depth+1)
		return !w.tree.Truncated
	})
}

// add adds a node; a pane or group with nothing to say is only walked
// through.
func (w *walker) add(props cached, depth int) {
	if props.name == "" && props.value == "" && !props.focused && depth > 0 {
		return
	}
	if w.added >= w.max {
		w.tree.Truncated = true
		return
	}
	w.added++
	w.tree.Nodes = append(w.tree.Nodes, desktop.Node{Depth: depth, Role: props.role, Name: props.name, Value: props.value,
		Bounds: props.bounds, Focused: props.focused, Disabled: !props.enabled, Ref: handle(w.top, props.runtimeID)})
}

// each calls f with each of element's cached children, in order, until f
// returns false.
func each(element *object, f func(child *object) bool) {
	var children *object
	if element.call(elementGetCachedChildren, uintptr(unsafe.Pointer(&children))) != nil || children == nil {
		return
	}
	defer children.release()
	var count int32
	if children.call(elementArrayLength, uintptr(unsafe.Pointer(&count))) != nil {
		return
	}
	for i := int32(0); i < count; i++ {
		var child *object
		if children.call(elementArrayGetElement, uintptr(i), uintptr(unsafe.Pointer(&child))) != nil || child == nil {
			continue
		}
		more := f(child)
		child.release()
		if !more {
			return
		}
	}
}

// properties reads element's cached properties. Password fields' values
// are never read.
func properties(element *object) cached {
	props := cached{enabled: true}
	read := func(id int32, f func(v *variant)) {
		var v variant
		if element.call(elementGetCachedPropertyValue, uintptr(id), uintptr(unsafe.Pointer(&v))) != nil {
			return
		}
		defer procVariantClear.Call(uintptr(unsafe.Pointer(&v)))
		f(&v)
	}
	read(propIsPassword, func(v *variant) { props.password = v.boolean() })
	read(propName, func(v *variant) { props.name = v.text() })
	if !props.password {
		read(propValueValue, func(v *variant) { props.value = v.text() })
	}
	read(propControlType, func(v *variant) {
		if id, ok := v.int32(); ok && id >= 50000 && int(id-50000) < len(controlTypes) {
			props.role = controlTypes[id-50000]
		}
	})
	read(propProcessID, func(v *variant) {
		if pid, ok := v.int32(); ok {
			props.pid = uint32(pid)
		}
	})
	read(propHasKeyboardFocus, func(v *variant) { props.focused = v.boolean() })
	read(propIsEnabled, func(v *variant) {
		if v.vt == vtBool {
			props.enabled = v.boolean()
		}
	})
	read(propIsOffscreen, func(v *variant) { props.offscreen = v.boolean() })
	read(propBoundingRectangle, func(v *variant) { props.bounds = v.rect() })
	read(propRuntimeID, func(v *variant) { props.runtimeID = v.int32s() })
	read(propNativeWindow, func(v *variant) {
		if handle, ok := v.int32(); ok {
			props.window = uintptr(uint32(handle))
		}
	})
	return props
}

func (v *variant) text() string {
	if v.vt != vtBSTR {
		return ""
	}
	text := *(**uint16)(unsafe.Pointer(&v.data[0]))
	if text == nil {
		return ""
	}
	return winapi.UTF16PtrToString(text)
}

func (v *variant) int32() (int32, bool) {
	if v.vt != vtI4 {
		return 0, false
	}
	return *(*int32)(unsafe.Pointer(&v.data[0])), true
}

func (v *variant) boolean() bool {
	return v.vt == vtBool && *(*int16)(unsafe.Pointer(&v.data[0])) == variantTrue
}

// int32s is an array of 32-bit integers, nil when v is none.
func (v *variant) int32s() []int32 {
	if v.vt != vtI4Array {
		return nil
	}
	array := *(**safeArray)(unsafe.Pointer(&v.data[0]))
	if array == nil || array.data == nil || array.dims != 1 || array.elementSize != 4 || array.count == 0 {
		return nil
	}
	return append([]int32(nil), unsafe.Slice((*int32)(array.data), array.count)...)
}

// rect is a bounding rectangle, an array of left, top, width and height;
// empty when the element has none.
func (v *variant) rect() image.Rectangle {
	if v.vt != vtR8Array {
		return image.Rectangle{}
	}
	array := *(**safeArray)(unsafe.Pointer(&v.data[0]))
	if array == nil || array.data == nil || array.dims != 1 || array.elementSize != 8 || array.count < 4 {
		return image.Rectangle{}
	}
	r := unsafe.Slice((*float64)(array.data), 4)
	for _, f := range r {
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return image.Rectangle{}
		}
	}
	if r[2] <= 0 || r[3] <= 0 {
		return image.Rectangle{}
	}
	x, y := int(math.Round(r[0])), int(math.Round(r[1]))
	return image.Rect(x, y, x+int(math.Round(r[2])), y+int(math.Round(r[3])))
}

// processName is the name of process pid's program, without .exe; "" when
// Windows won't say.
func processName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	process, err := winapi.OpenProcess(winapi.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer winapi.CloseHandle(process)
	buffer := make([]uint16, winapi.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if winapi.QueryFullProcessImageName(process, 0, &buffer[0], &size) != nil {
		return ""
	}
	name := filepath.Base(winapi.UTF16ToString(buffer[:size]))
	if strings.EqualFold(filepath.Ext(name), ".exe") {
		name = name[:len(name)-len(".exe")]
	}
	return name
}
