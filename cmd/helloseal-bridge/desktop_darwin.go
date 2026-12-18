//go:build darwin && cgo

package main

import (
	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/darwin"
)

func openDesktop() (client.Desktop, error) {
	d, err := darwin.Open()
	if err != nil {
		return client.Desktop{}, err
	}
	return client.Desktop{Screen: d, Input: d, Reader: d, Text: d, Closer: d}, nil
}
