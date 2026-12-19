package apps

import (
	"bufio"
	"errors"
	"io"
	"path/filepath"
	"strings"
)

// desktopEntry is the [Desktop Entry] group of an XDG desktop entry file
// (the Desktop Entry Specification), the fields an app menu reads.
type desktopEntry struct {
	// Path is the file the entry was read from, for the %k field code.
	Path        string
	Type        string
	Name        string
	GenericName string
	Keywords    []string
	Categories  []string
	Icon        string
	Exec        string
	TryExec     string
	// WMClass is the entry's StartupWMClass: the class (app id) of the
	// app's windows, where it differs from the entry's id.
	WMClass string
	// WorkDir is the entry's Path key: the directory the app runs in.
	WorkDir    string
	Terminal   bool
	NoDisplay  bool
	Hidden     bool
	OnlyShowIn []string
	NotShowIn  []string
}

// parseDesktopEntry reads the [Desktop Entry] group of r. Localized keys
// (Name[de]) and other groups (actions) are skipped.
func parseDesktopEntry(r io.Reader) (desktopEntry, error) {
	var entry desktopEntry
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	inGroup := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inGroup = line == "[Desktop Entry]"
			continue
		}
		if !inGroup {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), unescapeValue(strings.TrimSpace(value))
		switch key {
		case "Type":
			entry.Type = value
		case "Name":
			entry.Name = value
		case "GenericName":
			entry.GenericName = value
		case "Keywords":
			entry.Keywords = list(value)
		case "Categories":
			entry.Categories = list(value)
		case "Icon":
			entry.Icon = value
		case "Exec":
			entry.Exec = value
		case "TryExec":
			entry.TryExec = value
		case "StartupWMClass":
			entry.WMClass = value
		case "Path":
			entry.WorkDir = value
		case "Terminal":
			entry.Terminal = value == "true"
		case "NoDisplay":
			entry.NoDisplay = value == "true"
		case "Hidden":
			entry.Hidden = value == "true"
		case "OnlyShowIn":
			entry.OnlyShowIn = list(value)
		case "NotShowIn":
			entry.NotShowIn = list(value)
		}
	}
	return entry, scanner.Err()
}

// unescapeValue undoes a string value's escapes: \s, \n, \t, \r and \\.
func unescapeValue(value string) string {
	if !strings.Contains(value, `\`) {
		return value
	}
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' || i+1 == len(value) {
			b.WriteByte(value[i])
			continue
		}
		i++
		switch value[i] {
		case 's':
			b.WriteByte(' ')
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			b.WriteByte(value[i])
		}
	}
	return b.String()
}

// list splits a ;-separated list value.
func list(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ";") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// shown reports whether a menu on desktops (XDG_CURRENT_DESKTOP's names)
// lists the entry: an application that is neither hidden nor kept off this
// desktop.
func (e desktopEntry) shown(desktops []string) bool {
	if e.Type != "Application" || e.Hidden || e.NoDisplay || e.Name == "" || e.Exec == "" {
		return false
	}
	if len(e.OnlyShowIn) > 0 && !overlaps(e.OnlyShowIn, desktops) {
		return false
	}
	return !overlaps(e.NotShowIn, desktops)
}

func overlaps(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if strings.EqualFold(x, y) {
				return true
			}
		}
	}
	return false
}

// app is the entry as an App with desktop file id id.
func (e desktopEntry) app(id string) App {
	also := make([]string, 0, 1+len(e.Keywords)+len(e.Categories))
	if e.GenericName != "" {
		also = append(also, e.GenericName)
	}
	also = append(append(also, e.Keywords...), e.Categories...)
	entry := e
	windows := []string{e.WMClass}
	if words, err := execWords(e.Exec); err == nil && len(words) > 0 {
		windows = append(windows, filepath.Base(words[0]))
	}
	return App{Name: e.Name, ID: id, Also: also, windows: windows, entry: &entry}
}

// command is the entry's Exec line as a program and its arguments, with
// its field codes expanded for opening the app with no files: %f, %u and
// the rest go, %i becomes --icon and the icon, %c the name, %k the file.
func (e desktopEntry) command() ([]string, error) {
	words, err := execWords(e.Exec)
	if err != nil {
		return nil, err
	}
	var args []string
	for _, word := range words {
		switch word {
		case "%f", "%F", "%u", "%U", "%d", "%D", "%n", "%N", "%v", "%m":
			continue
		case "%i":
			if e.Icon != "" {
				args = append(args, "--icon", e.Icon)
			}
			continue
		case "%c":
			args = append(args, e.Name)
			continue
		case "%k":
			args = append(args, e.Path)
			continue
		}
		args = append(args, expandCodes(word, e))
	}
	if len(args) == 0 {
		return nil, errors.New("its Exec line names no program")
	}
	return args, nil
}

// expandCodes expands the field codes inside a word: %% is %, %c and %k
// as whole words; other codes inside a word are dropped.
func expandCodes(word string, e desktopEntry) string {
	if !strings.Contains(word, "%") {
		return word
	}
	var b strings.Builder
	for i := 0; i < len(word); i++ {
		if word[i] != '%' || i+1 == len(word) {
			b.WriteByte(word[i])
			continue
		}
		i++
		switch word[i] {
		case '%':
			b.WriteByte('%')
		case 'c':
			b.WriteString(e.Name)
		case 'k':
			b.WriteString(e.Path)
		}
	}
	return b.String()
}

// execWords splits an Exec value into words: spaces separate them, and a
// word in double quotes may hold spaces and the escapes \", \`, \$ and \\.
func execWords(exec string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(exec); i++ {
		c := exec[i]
		switch {
		case quoted && c == '\\' && i+1 < len(exec):
			i++
			word.WriteByte(exec[i])
		case quoted && c == '"':
			quoted = false
		case quoted:
			word.WriteByte(c)
		case c == '"':
			quoted, inWord = true, true
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if quoted {
		return nil, errors.New("its Exec line has an unclosed quote")
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}
