package client

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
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
	fake := &fakeDesktop{}
	installed := &fakeApps{installed: []apps.App{
		{Name: "kitty", ID: "kitty", Also: []string{"Terminal emulator", "System", "TerminalEmulator"}},
		{Name: "Console", ID: "org.gnome.Console", Also: []string{"Terminal", "System", "TerminalEmulator"}},
		{Name: "Firefox", ID: "firefox", Also: []string{"Web Browser", "Network", "WebBrowser"}},
	}}
	// No pointer or keyboard: opening an app needs neither.
	return newScreenControl(func() (Desktop, error) { return Desktop{Screen: fake, Apps: installed}, nil }, nil), fake, installed
}

// It returns once the app started, with no screenshot: the next look at
// the screen waits for its window.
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
	if !out.Success || out.Launched != "Firefox (Web Browser)" || strings.Join(installed.launched, ",") != "firefox" || out.ScreenshotResult != nil {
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
	s.open = func() (Desktop, error) { return Desktop{Screen: fake, Input: fake, Reader: fake, Apps: installed}, nil }
	no := false
	result := desktopCall(t, s, workspace.OpAct, workspace.ActInput{Screenshot: &no, Steps: []workspace.ActStep{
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
