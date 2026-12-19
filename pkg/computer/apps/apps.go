// Package apps finds and opens the apps installed on the person's computer,
// by the name a person would say: "kitty", "Terminal", "Google Chrome",
// "the browser". Each operating system lists its apps its own way:
//
//   - Linux: the XDG desktop entries of the app menu (*.desktop under
//     $XDG_DATA_HOME and $XDG_DATA_DIRS), launched from their Exec line.
//   - macOS: the .app bundles in the Applications folders, opened with
//     open -a.
//   - Windows: the Start menu's apps (Get-StartApps), desktop and Store
//     apps alike, opened through shell:AppsFolder.
//
// It imports only the standard library.
package apps

import (
	"fmt"
	"sort"
	"strings"
)

// App is one installed app.
type App struct {
	// Name is the app's name as the menu shows it.
	Name string
	// ID is how the system names the app: a desktop file id on Linux, the
	// bundle's path on macOS, the AppUserModelID on Windows.
	ID string
	// Also are other words the app answers to: its generic name (Terminal
	// emulator, Web browser), keywords and categories, where the system
	// lists them.
	Also []string
	// windows are other names the app's windows go by: the window class
	// its desktop entry gives and its program's name.
	windows []string

	// entry is the Linux desktop entry the app is launched from.
	entry *desktopEntry
}

// Label is the app as a list of choices shows it: its name, and its
// generic name when it has one.
func (a App) Label() string {
	if len(a.Also) > 0 && a.Also[0] != "" && !strings.EqualFold(a.Also[0], a.Name) {
		return a.Name + " (" + a.Also[0] + ")"
	}
	return a.Name
}

// Find picks the app name means from installed. It is the one app whose
// name or id is name, else the one whose name contains it, else the one
// whose other words (generic name, keywords, categories) match it. When
// none matches, or several match at the first level that matches any,
// found is false and choices are those apps (none when nothing matched).
func Find(installed []App, name string) (app App, choices []App, found bool) {
	want := normalize(name)
	if want == "" {
		return App{}, nil, false
	}
	var exact, named, also []App
	for _, candidate := range installed {
		switch {
		case normalize(candidate.Name) == want || normalize(candidate.ID) == want:
			exact = append(exact, candidate)
		case strings.Contains(normalize(candidate.Name), want):
			named = append(named, candidate)
		case matchesAny(candidate.Also, want):
			also = append(also, candidate)
		}
	}
	// Several apps of exactly that name are the same app listed twice
	// (a user entry over a system one comes first).
	if len(exact) > 0 {
		return exact[0], nil, true
	}
	for _, level := range [][]App{named, also} {
		switch len(level) {
		case 0:
			continue
		case 1:
			return level[0], nil, true
		}
		return App{}, level, false
	}
	return App{}, nil, false
}

// Owns reports whether a window of the app named windowApp, as the
// desktop lists windows (a window class, app id or app name), is the
// app's.
func (a App) Owns(windowApp string) bool {
	want := normalize(windowApp)
	if want == "" {
		return false
	}
	for _, name := range append([]string{a.Name, a.ID}, a.windows...) {
		if normalize(name) == want {
			return true
		}
	}
	return false
}

// NotFound says why name opened nothing: which apps it could mean, or,
// when it matched none, the names of the installed apps (at most limit).
func NotFound(installed []App, name string, choices []App, limit int) string {
	if len(choices) > 0 {
		return fmt.Sprintf("%q could mean %s; launch one of them by its name.", name, labels(choices, limit))
	}
	if len(installed) == 0 {
		return fmt.Sprintf("No app called %q is installed, and the computer lists no apps.", name)
	}
	return fmt.Sprintf("No app called %q is installed. Installed apps: %s.", name, labels(installed, limit))
}

// labels lists apps by Label, sorted, at most limit of them.
func labels(apps []App, limit int) string {
	names := make([]string, 0, len(apps))
	seen := map[string]bool{}
	for _, app := range apps {
		label := app.Label()
		if !seen[label] {
			seen[label] = true
			names = append(names, label)
		}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	more := ""
	if limit > 0 && len(names) > limit {
		more = fmt.Sprintf(" and %d more", len(names)-limit)
		names = names[:limit]
	}
	return strings.Join(names, ", ") + more
}

// normalize folds case and spacing, and drops a .app or .desktop suffix a
// name may carry.
func normalize(name string) string {
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	name = strings.TrimSuffix(name, ".desktop")
	return strings.TrimSuffix(name, ".app")
}

// matchesAny reports whether want is one of words, or a word of them, such
// as "terminal" in "Terminal emulator" or "TerminalEmulator".
func matchesAny(words []string, want string) bool {
	for _, word := range words {
		if strings.Contains(normalize(word), want) {
			return true
		}
	}
	return false
}
