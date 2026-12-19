package apps

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// System lists and opens the apps in the macOS Applications folders.
type System struct{}

// applicationFolders are where macOS keeps apps: the person's own first.
func applicationFolders() []string {
	folders := []string{}
	if home, err := os.UserHomeDir(); err == nil {
		folders = append(folders, filepath.Join(home, "Applications"))
	}
	return append(folders, "/Applications", "/Applications/Utilities", "/System/Applications", "/System/Applications/Utilities")
}

// Installed lists the .app bundles in the Applications folders and in
// their subfolders one level down, where vendors group their apps (such
// as /Applications/Microsoft Office/). Utilities is listed as a folder
// of its own.
func (System) Installed(ctx context.Context) ([]App, error) {
	seen := map[string]bool{}
	var installed []App
	add := func(path string) {
		name := strings.TrimSuffix(filepath.Base(path), ".app")
		if seen[strings.ToLower(name)] {
			return
		}
		seen[strings.ToLower(name)] = true
		installed = append(installed, App{Name: name, ID: path})
	}
	for _, folder := range applicationFolders() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			path := filepath.Join(folder, entry.Name())
			if strings.HasSuffix(entry.Name(), ".app") {
				add(path)
				continue
			}
			if !entry.IsDir() || entry.Name() == "Utilities" {
				continue
			}
			inner, err := os.ReadDir(path)
			if err != nil {
				continue
			}
			for _, app := range inner {
				if strings.HasSuffix(app.Name(), ".app") {
					add(filepath.Join(path, app.Name()))
				}
			}
		}
	}
	return installed, nil
}

// Launch opens the app with open -a, which brings it to the front when it
// is already running.
func (System) Launch(ctx context.Context, app App) error {
	out, err := exec.CommandContext(ctx, "open", "-a", app.ID).CombinedOutput()
	if err != nil {
		return fmt.Errorf("open %s: %s", app.Name, strings.TrimSpace(string(out)))
	}
	return nil
}
