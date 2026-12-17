//go:build !linux && !windows && !darwin

package main

import (
	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// openDesktop refuses: this system has no screen backend.
func openDesktop() (client.Desktop, error) {
	return client.Desktop{}, desktop.ErrUnsupported
}
