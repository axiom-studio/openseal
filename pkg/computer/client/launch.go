package client

import (
	"context"
	"strings"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/apps"
	"github.com/axiom-studio/openseal/pkg/computer/bridge"
	"github.com/axiom-studio/openseal/pkg/workspace"
)

// launchChoices bounds the apps a failed launch lists.
const launchChoices = 60

// launch opens the installed app name means (apps.Find) and returns it as
// the model reads it. A name that means no app, or several, fails with the
// apps it could mean, so the next call names one.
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
	if err := s.desktop.Apps.Launch(ctx, app); err != nil {
		return "", err
	}
	return app.Label(), nil
}

// waitToShow gives a launched app up to workspace.LaunchWaitMs to show:
// until the screen changes and settles. A screen that doesn't change (the
// app was in front already, or opened on another workspace) is no
// failure: the screenshot after it says the screen did not change, and a
// capture that fails is reported by that screenshot too. Only the call
// running out of time fails it.
func (s *screenControl) waitToShow(ctx context.Context, screenshot *bool) error {
	if !workspace.WantsScreenshot(screenshot) || s.desktop.Screen == nil {
		return nil
	}
	timeout := workspace.LaunchWaitMs * time.Millisecond
	if err := s.waitForChange(ctx, time.Now().Add(timeout), timeout); err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}
