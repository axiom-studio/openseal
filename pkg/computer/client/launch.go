package client

import (
	"context"
	"strings"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
)

// launchChoices bounds the apps a failed launch lists.
const launchChoices = 60

// launch opens the installed app name means (apps.Find) and returns it as
// the model reads it. An app with a window open already gets that window
// focused instead, where the desktop lists and focuses windows, so launch
// also switches to an open app. A name that means no app, or several,
// fails with the apps it could mean, so the next call names one.
func (s *screenControl) launch(ctx context.Context, name string) (string, error) {
	if s.desktop.Apps == nil {
		return "", unsupported("no app launcher")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", callError(bridge.ErrorFailed, "app is required.")
	}
	installed, err := s.desktop.Apps.Installed(ctx)
	if err != nil {
		return "", err
	}
	app, choices, found := apps.Find(installed, name)
	if !found {
		return "", callError(bridge.ErrorFailed, apps.NotFound(installed, name, choices, launchChoices))
	}
	if raised, err := s.raise(ctx, app); err != nil || raised {
		return app.Label(), err
	}
	if err := s.desktop.Apps.Launch(ctx, app); err != nil {
		return "", err
	}
	return app.Label(), nil
}

// raise focuses the app's most recently focused window, reporting whether
// it had one; false without an error where windows can't be listed and
// focused, and launch opens the app as before. s.mu is held.
func (s *screenControl) raise(ctx context.Context, app apps.App) (bool, error) {
	lister := s.desktop.Windows
	focuser, ok := lister.(WindowFocuser)
	if !ok {
		return false, nil
	}
	windows, err := lister.Windows(ctx)
	if err != nil {
		return false, nil
	}
	for _, window := range windows {
		if app.Owns(window.App) {
			return true, focuser.Focus(ctx, window)
		}
	}
	return false, nil
}
