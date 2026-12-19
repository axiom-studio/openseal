package decider

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// Memory keeps first steps that worked, by the request's words
// (RequestKey): "open spotify" opened Spotify. A later request of the same
// words acts from it at once and is checked after.
type Memory interface {
	Recall(key string) (Remembered, bool)
	Remember(key string, remembered Remembered)
	Forget(key string)
}

// Remembered is a first step that worked: the app it opened, and whether
// opening it was all the request asked for.
type Remembered struct {
	App  string `json:"app"`
	Only bool   `json:"only,omitempty"`
}

// RequestKey is a request's words as Memory keys them: the message's own
// words without its header line, lower case, without punctuation, one
// space apart.
func RequestKey(request string) string {
	var lines []string
	for _, line := range strings.Split(request, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			continue
		}
		lines = append(lines, line)
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, strings.Join(lines, " "))
	return strings.Join(strings.Fields(text), " ")
}

// DefaultMemorySize is how many first steps a FileMemory keeps.
const DefaultMemorySize = 64

// FileMemory is a Memory in a small JSON file, the most recently used
// first steps kept. One per person and computer: the app's own
// connection's folder.
type FileMemory struct {
	Path string
	// Size bounds the entries; 0 is DefaultMemorySize.
	Size int

	mu      sync.Mutex
	loaded  bool
	entries []memoryEntry
}

type memoryEntry struct {
	Key string `json:"key"`
	Remembered
}

var _ Memory = (*FileMemory)(nil)

func (m *FileMemory) Recall(key string) (Remembered, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	for i, e := range m.entries {
		if e.Key == key {
			// Most recently used first.
			m.entries = append(append([]memoryEntry{e}, m.entries[:i]...), m.entries[i+1:]...)
			m.save()
			return e.Remembered, true
		}
	}
	return Remembered{}, false
}

func (m *FileMemory) Remember(key string, remembered Remembered) {
	if key == "" || remembered.App == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	m.drop(key)
	m.entries = append([]memoryEntry{{Key: key, Remembered: remembered}}, m.entries...)
	size := m.Size
	if size <= 0 {
		size = DefaultMemorySize
	}
	if len(m.entries) > size {
		m.entries = m.entries[:size]
	}
	m.save()
}

func (m *FileMemory) Forget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.load()
	if m.drop(key) {
		m.save()
	}
}

func (m *FileMemory) drop(key string) bool {
	for i, e := range m.entries {
		if e.Key == key {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			return true
		}
	}
	return false
}

// load reads the file once; a missing or unreadable one is an empty
// memory (it only ever saves time).
func (m *FileMemory) load() {
	if m.loaded {
		return
	}
	m.loaded = true
	raw, err := os.ReadFile(m.Path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(raw, &m.entries)
}

// save writes the file whole, through a temporary file beside it.
func (m *FileMemory) save() {
	if m.Path == "" {
		return
	}
	raw, err := json.Marshal(m.entries)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(m.Path), 0o700); err != nil {
		return
	}
	temporary := m.Path + ".new"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return
	}
	if err := os.Rename(temporary, m.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(temporary)
	}
}
