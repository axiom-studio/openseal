// Package appproject defines OpenSeal projects: small TypeScript projects an
// Agent builds and edits file by file. A project is a set of UTF-8 text files
// at relative paths; src/App.tsx exports the default component the host
// renders. Each saved revision stores the whole project, so any revision can
// be previewed, downloaded or restored on its own.
//
// A project is one of two kinds. An app belongs to an agent: it is how people
// work with that agent, it lives in apps/<name>/ in any chat with the agent,
// and it is private to whoever can use the agent. A site is a website made in
// one chat, in sites/<name>/, and can be published at a public link.
//
// A project that keeps data has a database per person who uses it; its schema
// is the project's schema.sql, a list of numbered migrations (see
// SchemaFile).
package appproject

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/axiom-studio/openseal/pkg/chatpath"
)

const (
	// Entry is the module whose default export the host renders.
	Entry = "src/App.tsx"
	// MediaType identifies a stored app revision.
	MediaType = "application/vnd.openseal.app+json"
	// SiteMediaType identifies a stored site revision.
	SiteMediaType = "application/vnd.openseal.site+json"
	// Schema is the stored revision format.
	Schema = "openseal.dev/app/v1"

	MaximumFiles      = 300
	MaximumFileBytes  = 256 * 1024
	MaximumTotalBytes = 2 * 1024 * 1024
	MaximumPathBytes  = 200
	MaximumEdits      = 200
)

// Artifact types and id prefixes of saved projects: an agent's app, a chat's
// site and the public snapshot made when a site is published. Apps are never
// published.
const (
	AppArtifactType        = "app"
	SiteArtifactType       = "site"
	PublicSiteArtifactType = "public_site"

	AppIDPrefix        = "app-"
	SiteIDPrefix       = "site-"
	PublicSiteIDPrefix = "public-site-"

	// removal: apps-sites contract. Publications made before the split;
	// every one is migrated to public_site, and hosts still redirect their
	// links.
	PublishedAppArtifactType = "published_app"
	PublishedAppIDPrefix     = "published-app-"
)

// Patterns of host-assigned project ids: a prefix and the hex sha256 of the
// owner and the project's name (see AppID and SiteID).
const (
	AppIDPattern  = `^app-[a-f0-9]{64}$`
	SiteIDPattern = `^site-[a-f0-9]{64}$`
	// ProjectIDPattern matches either. Inputs that work on any project's
	// data, such as the database tool and a routine's appId, take it.
	ProjectIDPattern = `^(app|site)-[a-f0-9]{64}$`
	// AppNamePattern is an app's name: its directory under apps/ in every
	// chat with its agent, and with the agent the part of its id that
	// stays the same in every copy of the agent.
	AppNamePattern = `^[a-z0-9][a-z0-9-]{0,39}$`
)

var (
	appID     = regexp.MustCompile(AppIDPattern)
	siteID    = regexp.MustCompile(SiteIDPattern)
	projectID = regexp.MustCompile(ProjectIDPattern)
	appName   = regexp.MustCompile(AppNamePattern)
)

// AppID is the id of an agent's app: app-<sha256(agentID \0 name)>. It
// derives from the agent's stable id (its deployment id), never a chat, so
// every chat with the agent saves the same app under the same name, and a
// copy of the agent gets ids of its own.
func AppID(agentID, name string) string { return projectIDFor(AppIDPrefix, agentID, name) }

// SiteID is the id of a site made in a chat: site-<sha256(conversationID \0
// directory)>, where directory is the site's path, such as sites/garden.
func SiteID(conversationID, directory string) string {
	return projectIDFor(SiteIDPrefix, conversationID, directory)
}

func projectIDFor(prefix, owner, name string) string {
	sum := sha256.Sum256([]byte(owner + "\x00" + name))
	return prefix + hex.EncodeToString(sum[:])
}

// IsAppName reports whether name is a valid app name.
func IsAppName(name string) bool { return appName.MatchString(name) }

// AppName returns the name of the app a save_app path names. The path must
// be exactly apps/<name>: an app lives in the same directory in every chat
// with its agent.
func AppName(directory string) (string, error) {
	clean, err := chatpath.Clean(directory)
	if err != nil {
		return "", err
	}
	name, ok := strings.CutPrefix(clean, chatpath.Apps)
	if !ok || !IsAppName(name) {
		return "", fmt.Errorf("an app's path is %s<name>, where name is 1-40 lowercase letters, digits and dashes, such as %stracker; got %q", chatpath.Apps, chatpath.Apps, directory)
	}
	return name, nil
}

// AppDirectory is where an app's source lives in a chat: apps/<name>.
func AppDirectory(name string) string { return chatpath.Apps + name }

// SiteDirectory returns the cleaned path of a site's directory. A site lives
// under sites/, such as sites/garden.
func SiteDirectory(directory string) (string, error) {
	clean, err := chatpath.Clean(directory)
	if err != nil {
		return "", err
	}
	if rest, ok := strings.CutPrefix(clean, chatpath.Sites); !ok || rest == "" {
		return "", fmt.Errorf("a site's path is a directory under %s, such as %sgarden; got %q", chatpath.Sites, chatpath.Sites, directory)
	}
	return clean, nil
}

// IsProjectType reports whether an artifact type is a saved project: an
// agent's app or a chat's site.
func IsProjectType(artifactType string) bool {
	return artifactType == AppArtifactType || artifactType == SiteArtifactType
}

// IsPublicationType reports whether an artifact type is a published
// project snapshot.
//
// removal: apps-sites contract. "published_app" goes once publications are
// migrated to "public_site".
func IsPublicationType(artifactType string) bool {
	return artifactType == PublishedAppArtifactType || artifactType == PublicSiteArtifactType
}

// IsProjectMediaType reports whether a media type is a stored project
// revision, an app's or a site's; parameters are ignored.
func IsProjectMediaType(mediaType string) bool {
	base, _, _ := strings.Cut(mediaType, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	return base == MediaType || base == SiteMediaType
}

// IsAppID reports whether id is a host-assigned app id, app-<hex>.
func IsAppID(id string) bool { return appID.MatchString(id) }

// IsSiteID reports whether id is a host-assigned site id, site-<hex>.
func IsSiteID(id string) bool { return siteID.MatchString(id) }

// IsProjectID reports whether id is a host-assigned project id, app-<hex>
// or site-<hex>.
func IsProjectID(id string) bool { return projectID.MatchString(id) }

// Extensions an app may contain. Source is TypeScript; plain JavaScript is not
// accepted so every app type-checks the same way.
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

var extensions = map[string]bool{".ts": true, ".tsx": true, ".css": true, ".json": true, ".svg": true, ".md": true, ".txt": true}

// FileRef pins one chat file an app uses to the exact bytes it was saved
// with.
type FileRef struct {
	Digest    string `json:"digest"`
	MediaType string `json:"mediaType"`
}

// Project is one complete revision of an app's source.
type Project struct {
	Schema string            `json:"schema"`
	Title  string            `json:"title"`
	Files  map[string]string `json:"files"`
	// ChatFiles are the chat files the code uses by absolute path, such as
	// import hero from "/images/hero.png", keyed by path. The host derives
	// them from the code on every save; they are never edited. Only these
	// files are served with the app.
	ChatFiles map[string]FileRef `json:"chatFiles,omitempty"`
	// FilesVersion is the chat files snapshot ChatFiles were read from.
	FilesVersion int64 `json:"filesVersion,omitempty"`
}

// File is a path and its full content.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Replacement swaps one exact, unique occurrence of Find in Path.
type Replacement struct {
	Path    string `json:"path"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

// Edits change a project. They apply in order: writes, replacements, deletes.
type Edits struct {
	Write   []File        `json:"write,omitempty"`
	Replace []Replacement `json:"replace,omitempty"`
	Delete  []string      `json:"delete,omitempty"`
}

// ValidationError explains, in words an Agent can act on, why a project or
// edit was rejected. Nothing is saved when one is returned.
type ValidationError struct{ Reasons []string }

func (e *ValidationError) Error() string { return "app not saved: " + strings.Join(e.Reasons, "; ") }

func invalid(reasons ...string) error { return &ValidationError{Reasons: reasons} }

// IsValidationError reports whether err describes a rejected project or edit.
func IsValidationError(err error) bool {
	var target *ValidationError
	return errors.As(err, &target)
}

// CleanPath returns the canonical form of a project path, or an error for a
// path outside the project, hidden, or of an unsupported type.
func CleanPath(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > MaximumPathBytes || strings.ContainsAny(value, "\\\x00") || strings.HasPrefix(value, "/") {
		return "", fmt.Errorf("%q is not a relative project path", raw)
	}
	clean := path.Clean(value)
	if clean != value || clean == "." || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", fmt.Errorf("%q is not a canonical relative path (use %q style)", raw, "src/App.tsx")
	}
	for _, segment := range strings.Split(clean, "/") {
		if strings.HasPrefix(segment, ".") || segment == "node_modules" {
			return "", fmt.Errorf("%q uses a hidden or reserved folder", raw)
		}
		for _, r := range segment {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
				return "", fmt.Errorf("%q may use only letters, digits, '-', '_', '.' and '/'", raw)
			}
		}
	}
	if path.Ext(clean) == ".sql" && clean != SchemaFile {
		return "", fmt.Errorf("%q: the only SQL file an app may have is %s at the top of the project", raw, SchemaFile)
	}
	if !extensions[path.Ext(clean)] && clean != SchemaFile {
		return "", fmt.Errorf("%q has an unsupported type; use .ts, .tsx, .css, .json, .svg, .md, .txt or %s", raw, SchemaFile)
	}
	return clean, nil
}

// New creates a validated project from complete files.
func New(title string, files []File) (Project, error) {
	project := Project{Schema: Schema, Title: strings.TrimSpace(title), Files: map[string]string{}}
	var reasons []string
	for _, file := range files {
		clean, err := CleanPath(file.Path)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		if _, exists := project.Files[clean]; exists {
			reasons = append(reasons, fmt.Sprintf("%q appears more than once", clean))
			continue
		}
		project.Files[clean] = file.Content
	}
	if len(reasons) > 0 {
		return Project{}, invalid(reasons...)
	}
	return project, project.Validate()
}

// Validate checks limits, encoding and the entry module.
func (p Project) Validate() error {
	var reasons []string
	if p.Schema != Schema {
		reasons = append(reasons, "unknown app format")
	}
	if p.Title == "" || utf8.RuneCountInString(p.Title) > 300 {
		reasons = append(reasons, "title must be 1 to 300 characters")
	}
	if len(p.Files) == 0 {
		reasons = append(reasons, "an app needs at least "+Entry)
	}
	if len(p.Files) > MaximumFiles {
		reasons = append(reasons, fmt.Sprintf("an app may have at most %d files", MaximumFiles))
	}
	total := 0
	for _, name := range p.Paths() {
		content := p.Files[name]
		if clean, err := CleanPath(name); err != nil || clean != name {
			reasons = append(reasons, fmt.Sprintf("%q is not a valid project path", name))
		}
		if len(content) > MaximumFileBytes {
			reasons = append(reasons, fmt.Sprintf("%s is larger than %d KB", name, MaximumFileBytes/1024))
		}
		if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
			reasons = append(reasons, name+" must be UTF-8 text")
		}
		if path.Ext(name) == ".json" && !json.Valid([]byte(content)) {
			reasons = append(reasons, name+" is not valid JSON")
		}
		if name == SchemaFile {
			if _, err := ParseSchema(content); err != nil {
				reasons = append(reasons, err.(*ValidationError).Reasons...)
			}
		}
		total += len(content)
	}
	for name, ref := range p.ChatFiles {
		if clean, err := chatpath.Clean(name); err != nil || clean != name || !digestPattern.MatchString(ref.Digest) || ref.MediaType == "" || p.FilesVersion < 1 {
			reasons = append(reasons, fmt.Sprintf("chat file %q is not a valid reference", name))
		}
	}
	if total > MaximumTotalBytes {
		reasons = append(reasons, fmt.Sprintf("app source is larger than %d MB", MaximumTotalBytes/(1024*1024)))
	}
	if entry, ok := p.Files[Entry]; !ok {
		reasons = append(reasons, Entry+" is required and must export the default App component")
	} else if !strings.Contains(entry, "export default") {
		reasons = append(reasons, Entry+" must export the default App component")
	}
	if len(reasons) > 0 {
		return invalid(reasons...)
	}
	return nil
}

// Paths returns the project's file paths in a stable order.
func (p Project) Paths() []string {
	paths := make([]string, 0, len(p.Files))
	for name := range p.Files {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	return paths
}

// Apply returns a new validated project with edits applied. The receiver is
// never modified, and on any error nothing is applied.
func (p Project) Apply(title string, edits Edits) (Project, error) {
	if len(edits.Write)+len(edits.Replace)+len(edits.Delete) == 0 {
		return Project{}, invalid("no changes were given")
	}
	if len(edits.Write)+len(edits.Replace)+len(edits.Delete) > MaximumEdits {
		return Project{}, invalid(fmt.Sprintf("at most %d changes per save", MaximumEdits))
	}
	next := Project{Schema: Schema, Title: p.Title, Files: make(map[string]string, len(p.Files))}
	if strings.TrimSpace(title) != "" {
		next.Title = strings.TrimSpace(title)
	}
	for name, content := range p.Files {
		next.Files[name] = content
	}
	var reasons []string
	for _, file := range edits.Write {
		clean, err := CleanPath(file.Path)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		next.Files[clean] = file.Content
	}
	for _, change := range edits.Replace {
		clean, err := CleanPath(change.Path)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		content, ok := next.Files[clean]
		switch {
		case !ok:
			reasons = append(reasons, clean+" does not exist; write it instead")
		case change.Find == "":
			reasons = append(reasons, "replace in "+clean+" needs non-empty find text")
		case strings.Count(content, change.Find) != 1:
			reasons = append(reasons, replacementFeedback(content, change.Find, clean))
		default:
			next.Files[clean] = strings.Replace(content, change.Find, change.Replace, 1)
		}
	}
	for _, raw := range edits.Delete {
		clean, err := CleanPath(raw)
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		if _, ok := next.Files[clean]; !ok {
			reasons = append(reasons, clean+" does not exist")
			continue
		}
		delete(next.Files, clean)
	}
	if len(reasons) > 0 {
		return Project{}, invalid(reasons...)
	}
	return next, next.Validate()
}

// Limits on the context a failed replacement returns.
const (
	feedbackContextLines = 10
	feedbackContextBytes = 1536
	feedbackMatchLines   = 20
)

// replacementFeedback explains why find does not occur exactly once in
// content, with enough of the file for an Agent to correct the edit without
// re-reading it: the nearest context when nothing matched, or the line of each
// match when several did.
func replacementFeedback(content, find, file string) string {
	count := strings.Count(content, find)
	message := fmt.Sprintf("find text occurs %d times in %s; it must occur exactly once", count, file)
	if count > 1 {
		lines := matchLines(content, find)
		shown := lines
		if len(shown) > feedbackMatchLines {
			shown = shown[:feedbackMatchLines]
		}
		numbers := make([]string, len(shown))
		for i, line := range shown {
			numbers[i] = fmt.Sprint(line)
		}
		listed := strings.Join(numbers, ", ")
		if len(lines) > len(shown) {
			listed += fmt.Sprintf(" and %d more", len(lines)-len(shown))
		}
		return message + fmt.Sprintf(" (matches start at lines %s; use a longer find that includes nearby unique text)", listed)
	}
	anchor := ""
	for _, line := range strings.Split(find, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			anchor = trimmed
			break
		}
	}
	lines := strings.Split(content, "\n")
	at := -1
	if anchor != "" {
		for i, line := range lines {
			if strings.Contains(line, anchor) {
				at = i
				break
			}
		}
	}
	if at < 0 {
		return message + fmt.Sprintf(" (no line of %s contains the first line of find; call read_app for %s and copy the exact current text)", file, file)
	}
	start, end := at-feedbackContextLines, at+feedbackContextLines+1
	if start < 0 {
		start = 0
	}
	if end > len(lines) {
		end = len(lines)
	}
	rows := make([]string, 0, end-start)
	size := 0
	for i := start; i < end; i++ {
		line := lines[i]
		if i == at {
			line = truncateUTF8(line, feedbackContextBytes-32)
		}
		rows = append(rows, fmt.Sprintf("%d: %s", i+1, line))
		size += len(rows[len(rows)-1]) + 1
	}
	// Drop the line farthest from the anchor until the excerpt fits.
	first, last := 0, len(rows)-1
	for size > feedbackContextBytes && first < last {
		if at-(start+first) >= (start+last)-at {
			size -= len(rows[first]) + 1
			first++
		} else {
			size -= len(rows[last]) + 1
			last--
		}
	}
	excerpt := strings.Join(rows[first:last+1], "\n")
	return message + fmt.Sprintf(" (the first line of find appears at line %d, but the whole find text does not match exactly; copy it exactly, including whitespace and indentation, from these lines of %s:\n%s)", at+1, file, excerpt)
}

// matchLines returns the 1-based line on which each non-overlapping
// occurrence of find starts.
func matchLines(content, find string) []int {
	var lines []int
	offset, line := 0, 1
	for {
		index := strings.Index(content[offset:], find)
		if index < 0 {
			return lines
		}
		line += strings.Count(content[offset:offset+index], "\n")
		lines = append(lines, line)
		line += strings.Count(find, "\n")
		offset += index + len(find)
	}
}

func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit] + "..."
}

// Marshal encodes a validated project for storage.
func (p Project) Marshal() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

// Parse decodes and validates a stored project revision.
func Parse(data []byte) (Project, error) {
	var project Project
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&project); err != nil {
		return Project{}, fmt.Errorf("stored app is unreadable: %w", err)
	}
	return project, project.Validate()
}
