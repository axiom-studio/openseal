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
