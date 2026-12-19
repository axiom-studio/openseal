//go:build !darwin && !windows

package apps

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// System lists and opens the apps of the XDG app menu.
type System struct{}

// Installed lists the apps the menu shows. An entry in a directory earlier
// in the search path (the person's own, $XDG_DATA_HOME, first) replaces one
// with the same desktop file id later, even to hide it.
func (System) Installed(ctx context.Context) ([]App, error) {
	desktops := strings.Split(os.Getenv("XDG_CURRENT_DESKTOP"), ":")
	seen := map[string]bool{}
	var installed []App
	for _, base := range dataDirs() {
		root := filepath.Join(base, "applications")
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() || !strings.HasSuffix(path, ".desktop") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "-")
			if seen[id] {
				return nil
			}
			seen[id] = true
			entry, err := readDesktopEntry(path)
			if err != nil || !entry.shown(desktops) || !tryExec(entry.TryExec) {
				return nil
			}
			installed = append(installed, entry.app(strings.TrimSuffix(id, ".desktop")))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return installed, nil
}

func readDesktopEntry(path string) (desktopEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		return desktopEntry{}, err
	}
	defer file.Close()
	entry, err := parseDesktopEntry(file)
	entry.Path = path
	return entry, err
}

// dataDirs are $XDG_DATA_HOME and $XDG_DATA_DIRS, with the specification's
// defaults.
func dataDirs() []string {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		if dir, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(dir, ".local", "share")
		}
	}
	dirs := os.Getenv("XDG_DATA_DIRS")
	if dirs == "" {
		dirs = "/usr/local/share:/usr/share"
	}
	var all []string
	if home != "" {
		all = append(all, home)
	}
	for _, dir := range filepath.SplitList(dirs) {
		if dir != "" {
			all = append(all, dir)
		}
	}
	return all
}

// tryExec reports whether an entry's TryExec program is installed; an
// entry without one always is.
func tryExec(program string) bool {
	if program == "" {
		return true
	}
	_, err := exec.LookPath(program)
	return err == nil
}

// exitedWithin is how long Launch watches the app start: one that exits
// with an error by then failed to start. It is short, since the step waits
// for it; an app that fails later shows no window.
const exitedWithin = 150 * time.Millisecond

// Launch starts the app from its desktop entry, as the app menu does, in
// a session of its own. A terminal app opens in the terminal
// xdg-terminal-exec picks.
func (System) Launch(ctx context.Context, app App) error {
	if app.entry == nil {
		return fmt.Errorf("%s has no desktop entry to start it from", app.Name)
	}
	args, err := app.entry.command()
	if err != nil {
		return fmt.Errorf("%s can't be started: %w", app.Name, err)
	}
	if app.entry.Terminal {
		terminal, err := exec.LookPath("xdg-terminal-exec")
		if err != nil {
			return fmt.Errorf("%s runs in a terminal, and this computer has no xdg-terminal-exec to open one: open a terminal and run %s", app.Name, strings.Join(args, " "))
		}
		args = append([]string{terminal}, args...)
	}
	// A systemd service's processes stop with it (KillMode=control-group),
	// so an app started by a bridge running as one would close when the
	// bridge restarts. systemd-run gives the app a scope of its own in the
	// person's app.slice, where the desktop's own launchers put apps.
	if os.Getenv("INVOCATION_ID") != "" {
		if run, err := exec.LookPath("systemd-run"); err == nil {
			args = append([]string{run, "--user", "--scope", "--quiet", "--collect", "--slice=app.slice", "--"}, args...)
		}
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = app.entry.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", app.Name, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("%s exited right after it started (%s)", app.Name, exit.ProcessState)
		}
		return err
	case <-time.After(exitedWithin):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
