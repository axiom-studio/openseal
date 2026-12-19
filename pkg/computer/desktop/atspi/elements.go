package atspi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

const (
	ifaceAction       = "org.a11y.atspi.Action"
	ifaceEditableText = "org.a11y.atspi.EditableText"
	// actionTimeout bounds waiting for an action's answer. Toolkits run
	// the action before answering, and one that opens a modal dialog
	// answers only once the dialog closes; the action is done by then.
	actionTimeout = 500 * time.Millisecond
)

// pressActions are the names toolkits give an element's click, best
// first: GTK's buttons and menu items click, Qt's press, Chromium's
// click, jump (links) and activate, toggles toggle.
var pressActions = []string{"click", "press", "activate", "jump", "toggle", "open", "invoke", "select"}

// Elements acts on the elements Read returns, through AT-SPI, without the
// pointer (client.Elements). Its zero value is ready to use; each call
// connects to the accessibility bus afresh, as Read does.
type Elements struct{}

// noAction is err as one the element can't do through AT-SPI.
func noAction(what string, err error) error {
	if err == nil {
		return fmt.Errorf("%w: %s", desktop.ErrNoAction, what)
	}
	return fmt.Errorf("%w: %s: %v", desktop.ErrNoAction, what, err)
}

// element connects to the bus and finds node's object.
func element(ctx context.Context, node desktop.Node) (*dbus.Conn, object, error) {
	ref, ok := parseHandle(node.Ref)
	if !ok {
		return nil, object{}, noAction("it has no accessibility handle", nil)
	}
	conn, err := connect(ctx)
	if err != nil {
		return nil, object{}, err
	}
	return conn, ref, nil
}

func call(ctx context.Context, conn *dbus.Conn, ref object, timeout time.Duration, method string, args ...interface{}) *dbus.Call {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return conn.Object(ref.Name, ref.Path).CallWithContext(ctx, method, 0, args...)
}

// Press runs the element's click action, or its first action when none
// is named as one.
func (Elements) Press(ctx context.Context, node desktop.Node) error {
	conn, ref, err := element(ctx, node)
	if err != nil {
		return err
	}
	defer conn.Close()
	var actions []struct{ Name, Description, KeyBinding string }
	if err := call(ctx, conn, ref, callTimeout, ifaceAction+".GetActions").Store(&actions); err != nil {
		return noAction("it has no actions", err)
	}
	index := pressIndex(actions)
	if index < 0 {
		return noAction("it has no actions", nil)
	}
	// Out of time before the action was asked for: nothing was done, so
	// the caller may still use the pointer.
	if err := ctx.Err(); err != nil {
		return noAction("the accessibility tree did not answer in time", err)
	}
	// Asked for, the action counts as done even when its answer is late
	// (an action that opens a modal dialog answers once it closes), so the
	// caller never does it a second time with the pointer.
	var done bool
	err = call(context.WithoutCancel(ctx), conn, ref, actionTimeout, ifaceAction+".DoAction", int32(index)).Store(&done)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return nil
	case err != nil:
		return fmt.Errorf("press the element: %w", err)
	case !done:
		return noAction(fmt.Sprintf("its %s action did nothing", actions[index].Name), nil)
	}
	return nil
}

// pressIndex is the action a click runs: the best named one, else the
// first, which AT-SPI makes the default; -1 for none.
func pressIndex(actions []struct{ Name, Description, KeyBinding string }) int {
	for _, want := range pressActions {
		for i, action := range actions {
			if strings.EqualFold(strings.TrimSpace(action.Name), want) {
				return i
			}
		}
	}
	if len(actions) > 0 {
		return 0
	}
	return -1
}

// Focus gives the element the keyboard focus.
func (Elements) Focus(ctx context.Context, node desktop.Node) error {
	conn, ref, err := element(ctx, node)
	if err != nil {
		return err
	}
	defer conn.Close()
	var focused bool
	if err := call(ctx, conn, ref, callTimeout, ifaceComponent+".GrabFocus").Store(&focused); err != nil || !focused {
		return noAction("it can't take the focus", err)
	}
	return nil
}

// Insert puts text into an editable element at its caret, in place of its
// selection, or at its end when it has no caret.
func (Elements) Insert(ctx context.Context, node desktop.Node, text string) error {
	conn, ref, err := element(ctx, node)
	if err != nil {
		return err
	}
	defer conn.Close()
	at := int32(-1)
	if v, err := getProperty(ctx, conn, ref, ifaceText+".CaretOffset"); err == nil {
		at, _ = v.Value().(int32)
	}
	var start, end int32
	if call(ctx, conn, ref, callTimeout, ifaceText+".GetSelection", int32(0)).Store(&start, &end) == nil && start < end {
		var deleted bool
		if err := call(ctx, conn, ref, callTimeout, ifaceEditableText+".DeleteText", start, end).Store(&deleted); err != nil || !deleted {
			return noAction("its text can't be changed", err)
		}
		at = start
	}
	if at < 0 {
		v, err := getProperty(ctx, conn, ref, ifaceText+".CharacterCount")
		if err != nil {
			return noAction("it has no text", err)
		}
		at, _ = v.Value().(int32)
	}
	// The length is in bytes, as ATK takes it.
	var inserted bool
	if err := call(ctx, conn, ref, callTimeout, ifaceEditableText+".InsertText", at, text, int32(len(text))).Store(&inserted); err != nil || !inserted {
		return noAction("its text can't be changed", err)
	}
	return nil
}
