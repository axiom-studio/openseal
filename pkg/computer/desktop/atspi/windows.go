package atspi

import (
	"context"
	"fmt"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// Windows lists the showing top-level windows through AT-SPI: each one's
// app name and title, the active one focused. It reads names and states
// only, never a window's contents, so it is cheap. An app without an
// accessibility tree is missing from the list.
type Windows struct{}

func (Windows) Windows(ctx context.Context) ([]desktop.Window, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	r := &reader{ctx: ctx, conn: conn}
	apps, err := r.children(object{Name: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"})
	if err != nil {
		return nil, fmt.Errorf("list the windows: %w", err)
	}
	var windows []desktop.Window
	for _, app := range apps {
		if ctx.Err() != nil {
			break
		}
		children, err := r.children(app)
		if err != nil {
			continue
		}
		name := ""
		for _, window := range children {
			states := r.states(window)
			if !states[stateShowing] {
				continue
			}
			if name == "" {
				name = r.name(app)
			}
			windows = append(windows, desktop.Window{App: name, Title: r.name(window), Focused: states[stateActive]})
		}
	}
	return windows, nil
}
