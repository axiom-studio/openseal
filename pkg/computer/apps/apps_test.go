package apps

import (
	"strings"
	"testing"
)

var installed = []App{
	{Name: "kitty", ID: "kitty", Also: []string{"Terminal emulator", "System", "TerminalEmulator"}},
	{Name: "Console", ID: "org.gnome.Console", Also: []string{"Terminal", "System", "TerminalEmulator"}},
	{Name: "Google Chrome", ID: "google-chrome", Also: []string{"Web Browser", "Network", "WebBrowser"}},
	{Name: "Visual Studio Code", ID: "code", Also: []string{"Text Editor", "Development"}},
}

func TestFindPrefersTheNameThenWhatTheAppIs(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"kitty", "kitty"},
		{"  KITTY ", "kitty"},
		{"org.gnome.Console", "Console"},
		{"code", "Visual Studio Code"},
		{"chrome", "Google Chrome"},
		{"Google Chrome.app", "Google Chrome"},
		{"browser", "Google Chrome"},
		{"text editor", "Visual Studio Code"},
	} {
		app, choices, found := Find(installed, tc.name)
		if !found || app.Name != tc.want {
			t.Errorf("Find(%q) = %q, %v, %v; want %q", tc.name, app.Name, choices, found, tc.want)
		}
	}
}

func TestFindListsTheChoicesOfAnAmbiguousName(t *testing.T) {
	_, choices, found := Find(installed, "terminal")
	if found || len(choices) != 2 {
		t.Fatalf("terminal: found %v, choices %v", found, choices)
	}
	if text := NotFound(installed, "terminal", choices, 10); text != `"terminal" could mean Console (Terminal), kitty (Terminal emulator); launch one of them by its name.` {
		t.Fatalf("not found = %q", text)
	}
	_, choices, found = Find(installed, "photoshop")
	if found || choices != nil {
		t.Fatalf("photoshop: found %v, choices %v", found, choices)
	}
	if text := NotFound(installed, "photoshop", nil, 2); !strings.HasSuffix(text, "Installed apps: Console (Terminal), Google Chrome (Web Browser) and 2 more.") {
		t.Fatalf("not found = %q", text)
	}
	if _, _, found := Find(installed, " "); found {
		t.Fatal("an empty name found an app")
	}
}

func TestDesktopEntryParsesItsGroupOnly(t *testing.T) {
	entry, err := parseDesktopEntry(strings.NewReader(`# comment
[Desktop Entry]
Type=Application
Name=Foo Viewer
Name[de]=Foo Betrachter
GenericName=Image viewer
Keywords=picture;photo;
Categories=Graphics;Viewer;
Exec="/opt/foo app/foo" --name %c --open %U -x 100%%
Icon=foo
Path=/opt/foo app
Terminal=false

[Desktop Action new]
Name=New Window
Exec=foo --new
`))
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != "Foo Viewer" || entry.GenericName != "Image viewer" || strings.Join(entry.Keywords, ",") != "picture,photo" ||
		strings.Join(entry.Categories, ",") != "Graphics,Viewer" || entry.WorkDir != "/opt/foo app" || entry.Terminal {
		t.Fatalf("entry = %#v", entry)
	}
	args, err := entry.command()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(args, "|"); got != "/opt/foo app/foo|--name|Foo Viewer|--open|-x|100%" {
		t.Fatalf("command = %q", got)
	}
	app := entry.app("foo")
	if app.Label() != "Foo Viewer (Image viewer)" || !matchesAny(app.Also, "viewer") {
		t.Fatalf("app = %#v", app)
	}
}

func TestExecWordsUnquotes(t *testing.T) {
	words, err := execWords(`sh -c "echo \"hi\" \$HOME" %f`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(words, "|"); got != `sh|-c|echo "hi" $HOME|%f` {
		t.Fatalf("words = %q", got)
	}
	if _, err := execWords(`foo "bar`); err == nil {
		t.Fatal("an unclosed quote was accepted")
	}
}

func TestDesktopEntryShownOnlyWhereTheMenuListsIt(t *testing.T) {
	base := desktopEntry{Type: "Application", Name: "Foo", Exec: "foo"}
	for _, tc := range []struct {
		change func(*desktopEntry)
		want   bool
	}{
		{func(*desktopEntry) {}, true},
		{func(e *desktopEntry) { e.NoDisplay = true }, false},
		{func(e *desktopEntry) { e.Hidden = true }, false},
		{func(e *desktopEntry) { e.Type = "Link" }, false},
		{func(e *desktopEntry) { e.OnlyShowIn = []string{"KDE"} }, false},
		{func(e *desktopEntry) { e.OnlyShowIn = []string{"hyprland"} }, true},
		{func(e *desktopEntry) { e.NotShowIn = []string{"Hyprland"} }, false},
	} {
		entry := base
		tc.change(&entry)
		if got := entry.shown([]string{"Hyprland"}); got != tc.want {
			t.Errorf("shown(%#v) = %v, want %v", entry, got, tc.want)
		}
	}
}

// A window is the app's by its window class, program, id or name.
func TestAnAppOwnsItsWindowsByClassProgramOrName(t *testing.T) {
	entry, err := parseDesktopEntry(strings.NewReader("[Desktop Entry]\nName=Blender\nExec=/usr/bin/blender %f\nStartupWMClass=Blender-Main\n"))
	if err != nil {
		t.Fatal(err)
	}
	app := entry.app("org.blender.Blender")
	for _, window := range []string{"blender", "Blender-main", "org.blender.blender", "Blender"} {
		if !app.Owns(window) {
			t.Errorf("%s is not Blender's", window)
		}
	}
	if app.Owns("kitty") || app.Owns("") {
		t.Error("Blender owns kitty's windows")
	}
}
