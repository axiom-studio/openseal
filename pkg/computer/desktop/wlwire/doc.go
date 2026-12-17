// Package wlwire is a minimal Wayland client: the wire protocol over the
// compositor's socket, in pure Go. It sends requests and reads events and
// knows no interface; the packages that speak to wlroots-family
// compositors (wlrinput, wlrscreen) declare the opcodes they use.
package wlwire
