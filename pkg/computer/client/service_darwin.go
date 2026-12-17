//go:build darwin

package client

// NewService is the bridge's background service on macOS: a LaunchAgent
// kept alive while options.KeepAliveFile exists.
func NewService(options ServiceOptions) ServiceManager {
	return launchdService{options}
}
