//go:build darwin && !cgo

package main

import (
	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/darwin"
)

// openDesktop reports why this build cannot: macOS's screen and input APIs
// need cgo.
func openDesktop() (client.Desktop, error) {
	_, err := darwin.Open()
	return client.Desktop{}, err
}
