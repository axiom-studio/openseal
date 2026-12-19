//go:build !darwin && !windows

package apps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEntry(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The person's own entries replace the system's with the same id, even to
// hide one; entries in subfolders get the folder in their id.
func TestInstalledReadsTheMenuInSearchOrder(t *testing.T) {
	home, system := t.TempDir(), t.TempDir()
	t.Setenv("XDG_DATA_HOME", home)
	t.Setenv("XDG_DATA_DIRS", system)
	t.Setenv("XDG_CURRENT_DESKTOP", "Hyprland")
	writeEntry(t, filepath.Join(system, "applications", "kitty.desktop"), "[Desktop Entry]\nType=Application\nName=kitty\nExec=kitty\n")
	writeEntry(t, filepath.Join(home, "applications", "kitty.desktop"), "[Desktop Entry]\nType=Application\nName=kitty (mine)\nExec=kitty --single-instance\n")
	writeEntry(t, filepath.Join(system, "applications", "xterm.desktop"), "[Desktop Entry]\nType=Application\nName=XTerm\nExec=xterm\n")
	writeEntry(t, filepath.Join(home, "applications", "xterm.desktop"), "[Desktop Entry]\nType=Application\nName=XTerm\nExec=xterm\nHidden=true\n")
	writeEntry(t, filepath.Join(system, "applications", "vendor", "tool.desktop"), "[Desktop Entry]\nType=Application\nName=Tool\nExec=tool\n")
	writeEntry(t, filepath.Join(system, "applications", "missing.desktop"), "[Desktop Entry]\nType=Application\nName=Missing\nExec=missing\nTryExec=helloseal-no-such-program\n")
	got, err := System{}.Installed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, app := range got {
		names = append(names, app.ID+"="+app.Name)
	}
	if strings.Join(names, ",") != "kitty=kitty (mine),vendor-tool=Tool" {
		t.Fatalf("installed = %v", names)
	}
}

func TestLaunchReportsAnAppThatExitsAtOnce(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	ok := desktopEntry{Type: "Application", Name: "True", Exec: "true"}.app("true")
	if err := (System{}).Launch(t.Context(), ok); err != nil {
		t.Fatalf("launch true: %v", err)
	}
	failing := desktopEntry{Type: "Application", Name: "False", Exec: "false"}.app("false")
	if err := (System{}).Launch(t.Context(), failing); err == nil || !strings.Contains(err.Error(), "False exited right after it started") {
		t.Fatalf("launch false: %v", err)
	}
	if err := (System{}).Launch(t.Context(), App{Name: "Bare"}); err == nil {
		t.Fatal("an app without a desktop entry launched")
	}
}
