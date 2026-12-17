//go:build !linux && !darwin && !windows

package client

import "context"

// NewService on a system without a supported service manager refuses every
// action with what to do instead.
func NewService(options ServiceOptions) ServiceManager { return unsupportedService{name: options.Name} }

type unsupportedService struct{ name string }

func (u unsupportedService) err() error {
	return &ErrNoServiceManager{Message: u.name + " can't install a background service on this system. Run " + u.name + " start yourself."}
}
func (u unsupportedService) Install(context.Context) error { return u.err() }
func (unsupportedService) Uninstall(context.Context) error { return nil }
func (unsupportedService) Restart(context.Context) error   { return ErrServiceNotInstalled }
func (unsupportedService) Logs() string                    { return "" }
func (unsupportedService) Notes() []string                 { return nil }
func (unsupportedService) Status(context.Context) (ServiceStatus, error) {
	return ServiceStatus{}, nil
}
