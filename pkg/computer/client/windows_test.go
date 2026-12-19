package client

import (
	"context"
	"errors"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

type listedWindows []desktop.Window

func (w listedWindows) Windows(context.Context) ([]desktop.Window, error) { return w, nil }

func TestExecutorListsTheDesktopsWindows(t *testing.T) {
	listed := listedWindows{{App: "Firefox", Title: "Inbox", Focused: true}}
	executor := NewExecutor(nil, ExecutorOptions{Desktop: func() (Desktop, error) { return Desktop{Windows: listed}, nil }})
	windows, err := executor.Windows(context.Background())
	if err != nil || len(windows) != 1 || !windows[0].Focused {
		t.Fatalf("windows %+v, %v", windows, err)
	}
	blind := NewExecutor(nil, ExecutorOptions{Desktop: func() (Desktop, error) { return Desktop{}, nil }})
	if _, err := blind.Windows(context.Background()); !errors.Is(err, desktop.ErrUnsupported) {
		t.Fatalf("err %v; want unsupported without a list", err)
	}
}
