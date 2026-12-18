// Package instance keeps one copy of the bridge serving a computer: a lock
// on a file in the bridge's config folder, held while the bridge runs and
// let go when its process ends, however it ends. Every build of the bridge
// (the desktop app, its headless build and the command line) takes the
// same lock, so two can't poll as the same computer at once.
package instance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// File is the lock's name in the config folder.
const File = "app.lock"

// ErrRunning means another copy holds the lock.
var ErrRunning = errors.New("the HelloSeal bridge is already running on this computer")

// Lock is a held lock; Release lets it go.
type Lock struct{ file *os.File }

// Acquire takes the lock in dir, trying again until ctx ends: a background
// service waits for a copy the person started to quit, then takes over. It
// returns ErrRunning when ctx ends first; an ended ctx tries once.
func Acquire(ctx context.Context, dir string) (*Lock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, File), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the bridge's lock: %w", err)
	}
	for {
		err := lock(file)
		if err == nil {
			return &Lock{file: file}, nil
		}
		if !errors.Is(err, errHeld) {
			file.Close()
			return nil, fmt.Errorf("lock the bridge: %w", err)
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ErrRunning
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// TryAcquire takes the lock in dir if no other copy holds it, else returns
// ErrRunning.
func TryAcquire(dir string) (*Lock, error) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return Acquire(ended, dir)
}

// Release lets the lock go.
func (l *Lock) Release() error {
	unlock(l.file)
	return l.file.Close()
}

var errHeld = errors.New("held by another process")
