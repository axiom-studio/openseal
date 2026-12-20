package client

import (
	"context"
	"encoding/json"
	"image"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// fakeApps is an installed-app list that records what it launched.
type fakeApps struct {
	installed []apps.App
	launched  []string
}

func (f *fakeApps) Installed(context.Context) ([]apps.App, error) { return f.installed, nil }

func (f *fakeApps) Launch(_ context.Context, app apps.App) error {
	f.launched = append(f.launched, app.ID)
	return nil
}

func newLaunchScreen() (*screenControl, *fakeDesktop, *fakeApps) {
	fake := &fakeDesktop{displays: []desktop.Display{{Bounds: image.Rect(0, 0, 1024, 640), Primary: true}}}
	installed := &fakeApps{installed: []apps.App{
		{Name: "kitty", ID: "kitty", Also: []string{"Terminal emulator", "System", "TerminalEmulator"}},
		{Name: "Console", ID: "org.gnome.Console", Also: []string{"Terminal", "System", "TerminalEmulator"}},
		{Name: "Firefox", ID: "firefox", Also: []string{"Web Browser", "Network", "WebBrowser"}},
	}}
	// No pointer or keyboard: opening an app needs neither.
	s := newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Apps: installed}, nil }, nil)
	// The fake screen never changes: don't wait for the app's window.
	s.launchWait = 0
	return s, fake, installed
}

// It answers with the screen after the app started, like every action.
func TestLaunchOpensTheAppNamed(t *testing.T) {
	s, _, installed := newLaunchScreen()
	result := desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "browser"})
	if !result.OK {
		t.Fatalf("launch: %+v", result.Error)
	}
	var out workspace.DesktopActionResult
	if err := json.Unmarshal(result.Result, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Success || out.Launched != "Firefox (Web Browser)" || strings.Join(installed.launched, ",") != "firefox" || out.ScreenshotResult == nil {
		t.Fatalf("launch result = %s, launched %v", result.Result, installed.launched)
	}
}

// A name that means several apps opens none and lists them; one that means
// none lists what is installed.
func TestLaunchListsTheAppsANameCouldMean(t *testing.T) {
	s, _, installed := newLaunchScreen()
	result := desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "terminal"})
	if result.OK || !strings.Contains(result.Error.Message, "Console (Terminal), kitty (Terminal emulator)") {
		t.Fatalf("terminal = %+v", result.Error)
	}
	result = desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "Photoshop"})
	if result.OK || !strings.Contains(result.Error.Message, `No app called "Photoshop" is installed. Installed apps: Console (Terminal), Firefox (Web Browser), kitty (Terminal emulator).`) {
		t.Fatalf("photoshop = %+v", result.Error)
	}
	if len(installed.launched) != 0 {
		t.Fatalf("launched %v", installed.launched)
	}
}

func TestActLaunchesAnAppAsAStep(t *testing.T) {
	s, fake := newFakeScreen()
	installed := &fakeApps{installed: []apps.App{{Name: "kitty", ID: "kitty"}}}
	s.open = func() (Desktop, error) { return Desktop{Screen: fake, Input: fake, Apps: installed}, nil }
	result := desktopCall(t, s, workspace.OpAct, workspace.ActInput{Steps: []workspace.ActStep{
		{Op: workspace.OpLaunch, App: "Kitty"},
		{Op: workspace.OpType, Text: "ls"},
	}})
	if !result.OK {
		t.Fatalf("act: %+v", result.Error)
	}
	fake.took(t, "type ls")
	if strings.Join(installed.launched, ",") != "kitty" {
		t.Fatalf("launched %v", installed.launched)
	}
}

func TestLaunchWithoutALauncherIsUnsupported(t *testing.T) {
	s, _ := newFakeScreen()
	result := desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "kitty"})
	if result.OK || !strings.Contains(result.Error.Message, "no app launcher") {
		t.Fatalf("launch = %+v", result.Error)
	}
}

// focusingWindows lists windows and records the one it focused.
type focusingWindows struct {
	windows []desktop.Window
	focused []string
}

func (f *focusingWindows) Windows(context.Context) ([]desktop.Window, error) { return f.windows, nil }

func (f *focusingWindows) Focus(_ context.Context, window desktop.Window) error {
	f.focused = append(f.focused, window.ID)
	return nil
}

// An app with a window open is switched to, not started again; one
// without is started.
func TestLaunchFocusesAnOpenAppsWindow(t *testing.T) {
	installed := &fakeApps{installed: []apps.App{
		{Name: "Firefox", ID: "firefox", Also: []string{"Web Browser"}},
		{Name: "kitty", ID: "kitty"},
	}}
	windows := &focusingWindows{windows: []desktop.Window{
		{App: "kitty", Title: "~", Focused: true, ID: "0x1"},
		{App: "Firefox", Title: "Docs", ID: "0x2"},
		{App: "firefox", Title: "Mail", ID: "0x3"},
	}}
	s := newScreenControl(func() (Desktop, error) {
		return Desktop{Screen: &fakeDesktop{}, Apps: installed, Windows: windows}, nil
	}, nil)
	s.launchWait = 0
	result := desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "firefox"})
	if !result.OK || strings.Join(windows.focused, ",") != "0x2" || len(installed.launched) != 0 {
		t.Fatalf("launch = %+v, focused %v, launched %v", result.Error, windows.focused, installed.launched)
	}
	windows.windows = windows.windows[:1]
	desktopCall(t, s, workspace.OpLaunch, workspace.LaunchInput{App: "firefox"})
	if strings.Join(installed.launched, ",") != "firefox" {
		t.Fatalf("launched %v", installed.launched)
	}
}
