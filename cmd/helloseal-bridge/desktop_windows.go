package main

import (
	"github.com/axiom-studio/openseal/pkg/computer/client"
	"github.com/axiom-studio/openseal/pkg/computer/desktop/windows"
)

func openDesktop() (client.Desktop, error) {
	d, err := windows.Open()
	if err != nil {
		return client.Desktop{}, err
	}
	return client.Desktop{Screen: d, Input: d, Reader: d, Text: d, Closer: d}, nil
}
