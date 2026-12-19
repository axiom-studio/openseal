package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// Elements acts on the accessibility tree's elements directly (AT-SPI
// actions and editable text, AX actions and attributes, UI Automation
// patterns), so clicking or typing into a named element leaves the
// person's pointer alone. Each node is one the ScreenReader returned. A
// method fails with an error wrapping desktop.ErrNoAction when the element
// can't do it that way; the bridge then uses the pointer or the keyboard.
type Elements interface {
	// Press does what a click on node does: its default action.
	Press(ctx context.Context, node desktop.Node) error
	// Focus gives node the keyboard focus.
	Focus(ctx context.Context, node desktop.Node) error
	// Insert puts text into node as typing it there would: at its caret,
	// in place of its selection, or at its end.
	Insert(ctx context.Context, node desktop.Node, text string) error
}

// clickElement clicks the element c through accessibility when it is a
// plain click and the element can be pressed, else with the pointer at
// its centre.
func (s *screenControl) clickElement(ctx context.Context, in workspace.PointerInput, which desktop.Button, c candidate) error {
	plain := which == desktop.ButtonLeft && bounded(in.Clicks, 1, 1, workspace.MaximumClicks) == 1 && len(in.Modifiers) == 0
	if !plain || s.desktop.Elements == nil {
		if !c.placed() {
			return unplacedError(c)
		}
		return s.press(ctx, in, which, c.centre())
	}
	if in.Consequential {
		step := Pending{Op: workspace.OpClick, Summary: clickSummary(in, 1)}
		if c.placed() {
			at := c.centre()
			step.At = &at
		}
		if err := s.confirmed(ctx, step); err != nil {
			return err
		}
		in.Consequential = false
	}
	// Clicking a field focuses it; its own action may submit it (GTK's
	// entries activate as Enter does). Keys follow the focused window, so
	// a field of another one takes a real click.
	act := s.desktop.Elements.Press
	if workspace.RoleMatches(c.node.Role, "textbox") {
		if !c.focused && c.placed() {
			return s.press(ctx, in, which, c.centre())
		}
		act = s.desktop.Elements.Focus
	}
	if c.placed() {
		s.pointAt(ctx, c.centre())
	}
	started := time.Now()
	err := s.onElement(ctx, act, c.node)
	if err == nil {
		s.logClick("accessibility", started)
		s.pointPress(true)
		s.pointPress(false)
		return nil
	}
	if !errors.Is(err, desktop.ErrNoAction) {
		return err
	}
	if !c.placed() {
		return unplacedError(c)
	}
	s.logClickFallback(err, started)
	return s.press(ctx, in, which, c.centre())
}

// typeInto types text into the element target names: through
// accessibility when the element takes it, else by focusing it and
// typing when it is in the focused window, else by clicking it and
// typing. Text with line breaks or tabs
// is always typed, since those are keys the app acts on (a newline sends
// many a message).
func (s *screenControl) typeInto(ctx context.Context, target workspace.Target, in workspace.TypeInput) error {
	c, _, err := s.locate(ctx, target)
	if err != nil {
		return err
	}
	if s.desktop.Elements != nil {
		if c.placed() {
			s.pointAt(ctx, c.centre())
		}
		if !strings.ContainsAny(in.Text, "\n\r\t") {
			err := s.onElement(ctx, func(ctx context.Context, node desktop.Node) error {
				return s.desktop.Elements.Insert(ctx, node, in.Text)
			}, c.node)
			if !errors.Is(err, desktop.ErrNoAction) {
				return err
			}
		}
		// Keys go to the focused window, so focusing an element of another
		// one would type them elsewhere: that takes a click.
		if c.focused {
			err := s.onElement(ctx, s.desktop.Elements.Focus, c.node)
			if err == nil {
				if err := settle(ctx, stepPause); err != nil {
					return err
				}
				return s.typeText(ctx, in)
			}
			if !errors.Is(err, desktop.ErrNoAction) {
				return err
			}
		}
	}
	if !c.placed() {
		return unplacedError(c)
	}
	if err := s.press(ctx, workspace.PointerInput{}, desktop.ButtonLeft, c.centre()); err != nil {
		return err
	}
	if err := settle(ctx, stepPause); err != nil {
		return err
	}
	return s.typeText(ctx, in)
}

// unplacedError is an element found by name that can only be reached
// with the pointer, but the tree doesn't say where it is.
func unplacedError(c candidate) error {
	text := c.node.Name
	if strings.TrimSpace(text) == "" {
		text = c.node.Value
	}
	return callError(bridge.ErrorFailed, fmt.Sprintf("Found %s %q, but it can't be used without the pointer and this computer can't tell where it is on the screen; click x and y from a screenshot instead.",
		c.node.Role, clip(text)))
}
