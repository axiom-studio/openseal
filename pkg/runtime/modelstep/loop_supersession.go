package modelstep

import (
	"encoding/json"
	"strings"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Superseded tool results (render rule R4). A tool entry stamped with a
// Supersession (its action declared supersedes) whose result a later entry
// of the same group replaced renders as one line instead of its result. Only
// the newest result of each group and key stays verbatim. This is a view
// rule: the stored entry keeps its full result, so session readers and
// history tools see it unchanged.
//
//   - Only completed entries whose result succeeded take part, so a failed
//     or refused call never hides the last good state.
//   - The key is the values of the declared key fields in the result's
//     output object (the governed result {"output": {...}}). A result whose
//     output lacks a key field, or has a non-scalar or empty value there,
//     takes no part.
//   - Order is path order, so the view depends only on the path: the same
//     path always renders the same bytes.
//   - An ImagesOnly entry keeps its text and JSON when superseded; only its
//     images become a one-line note. It takes part only when it has an
//     image, so a result without one never hides an earlier picture.
//   - Pictures go by group alone: every result with a picture loses its
//     images to the next result of its group that has one, whatever their
//     keys (a zoom, the full screen, another display, a click's picture
//     after it), and keeps its text as an ImagesOnly entry does. Only the
//     newest picture of a group reaches the model; the keyed rule above
//     still stubs a whole result its key's newer result replaced.
//   - Each superseded entry names the entry that replaced it first, so its
//     stub never changes when still later results arrive. A newer result
//     changes the earlier prompt bytes once (its predecessor turns into a
//     stub), which costs one prompt cache miss from that point; every later
//     step reuses the stubbed prefix.

// supersededResult is the entry that replaced a result first.
type supersededResult struct {
	index  int    // position of the replacing entry in path.Entries
	callID string // its tool call id, as the model saw it
	// images is true when only the entry's images are replaced: its text
	// and JSON stay.
	images bool
}

// supersededToolResults maps the ID of each superseded tool entry on the
// path to the entry that replaced it first. Tool entries whose call is not
// on the path (R3) take no part.
func supersededToolResults(entries []*models.SessionEntry) map[string]supersededResult {
	calls := map[string]bool{}
	for _, entry := range entries {
		if entry == nil || entry.Type != models.SessionEntryAssistant || entry.Assistant == nil {
			continue
		}
		for _, call := range entry.Assistant.ToolCalls {
			calls[entry.StepID+"\x00"+call.ID] = true
		}
	}
	superseded := map[string]supersededResult{}
	latest := map[string]*models.SessionEntry{}
	for i, entry := range entries {
		key, ok := supersessionKey(entry)
		if !ok || !calls[entry.StepID+"\x00"+entry.ToolCallID] {
			continue
		}
		if previous := latest[key]; previous != nil {
			superseded[previous.ID] = supersededResult{index: i, callID: entry.ToolCallID, images: previous.Tool.Supersession.ImagesOnly}
		}
		latest[key] = entry
	}
	// Pictures by group: what the keyed pass left whole loses its images
	// to the group's next picture.
	pictures := map[string]*models.SessionEntry{}
	for i, entry := range entries {
		group, ok := pictureGroup(entry)
		if !ok || !calls[entry.StepID+"\x00"+entry.ToolCallID] {
			continue
		}
		if previous := pictures[group]; previous != nil {
			if _, done := superseded[previous.ID]; !done {
				superseded[previous.ID] = supersededResult{index: i, callID: entry.ToolCallID, images: true}
			}
		}
		pictures[group] = entry
	}
	if len(superseded) == 0 {
		return nil
	}
	return superseded
}

// pictureGroup is the supersession group of a stamped tool entry whose
// succeeded result has a picture, or false when the entry takes no part.
func pictureGroup(entry *models.SessionEntry) (string, bool) {
	if entry == nil || entry.Type != models.SessionEntryTool || entry.Tool == nil || entry.Tool.Supersession == nil {
		return "", false
	}
	result := entry.Tool.Result
	if entry.State != models.ToolEntryCompleted || result == nil || result.Status != models.ToolResultSucceeded || imageParts(result.Content) == 0 {
		return "", false
	}
	return entry.Tool.Supersession.Group, true
}

// keyGroup is the group of a key rawSupersessionKey built.
func keyGroup(key string) string {
	var parts []json.RawMessage
	var group string
	if json.Unmarshal([]byte(key), &parts) != nil || len(parts) == 0 || json.Unmarshal(parts[0], &group) != nil {
		return ""
	}
	return group
}

// supersessionKey is the group and key of a stamped tool entry whose result
// succeeded, or false when the entry takes no part.
func supersessionKey(entry *models.SessionEntry) (string, bool) {
	if entry == nil || entry.Type != models.SessionEntryTool || entry.Tool == nil || entry.Tool.Supersession == nil {
		return "", false
	}
	result := entry.Tool.Result
	if entry.State != models.ToolEntryCompleted || result == nil || result.Status != models.ToolResultSucceeded || len(result.Content) == 0 {
		return "", false
	}
	part := result.Content[0]
	if part.Type != models.ContentPartJSON {
		return "", false
	}
	var value struct {
		Output map[string]json.RawMessage `json:"output"`
	}
	if json.Unmarshal(part.Value, &value) != nil || value.Output == nil {
		return "", false
	}
	supersession := entry.Tool.Supersession
	if supersession.ImagesOnly && imageParts(result.Content) == 0 {
		return "", false
	}
	return rawSupersessionKey(supersession, value.Output)
}

// SupersessionKey is the group and key a result with output takes part in
// supersession under (render R4), or false when output lacks a key field
// or has a non-scalar or empty value there. An observation of the same
// screen carries it (UserEntry.SupersessionKey), so a later result
// replaces its pictures too.
func SupersessionKey(supersession *models.ToolSupersession, output map[string]interface{}) (string, bool) {
	if supersession == nil {
		return "", false
	}
	raw := make(map[string]json.RawMessage, len(supersession.KeyFields))
	for _, field := range supersession.KeyFields {
		encoded, err := json.Marshal(output[field])
		if err != nil {
			return "", false
		}
		raw[field] = encoded
	}
	return rawSupersessionKey(supersession, raw)
}

func rawSupersessionKey(supersession *models.ToolSupersession, output map[string]json.RawMessage) (string, bool) {
	values := make([]string, 0, len(supersession.KeyFields))
	for _, field := range supersession.KeyFields {
		raw := strings.TrimSpace(string(output[field]))
		if raw == "" || raw == "null" || raw == `""` || raw[0] == '{' || raw[0] == '[' {
			return "", false
		}
		values = append(values, raw)
	}
	if len(values) == 0 {
		return "", false
	}
	// The key is stored (UserEntry.SupersessionKey, a jsonb column in
	// Postgres), so it is written as a JSON array: unambiguous, and never
	// holding a NUL, which jsonb refuses.
	group, err := json.Marshal(supersession.Group)
	if err != nil {
		return "", false
	}
	return "[" + string(group) + "," + strings.Join(values, ",") + "]", true
}

// supersededToolText is the one line a superseded result renders as.
func supersededToolText(action, callID string) string {
	return "[Superseded: this " + action + " result was replaced by a later one (tool call " + callID + ").]"
}

// supersededImageText is the one line a result's images render as once a
// later picture replaced them.
func supersededImageText(action, callID string) string {
	return "[Superseded: this " + action + " result's image was replaced by a later one (tool call " + callID + ").]"
}

// imageParts counts the image parts of content.
func imageParts(content []models.ContentPart) int64 {
	var images int64
	for _, part := range content {
		if part.Type == models.ContentPartImage {
			images++
		}
	}
	return images
}

// withoutImages is content with its images dropped and note after the
// rest.
func withoutImages(content []models.ContentPart, note string) []models.ContentPart {
	kept := make([]models.ContentPart, 0, len(content)+1)
	for _, part := range content {
		if part.Type != models.ContentPartImage {
			kept = append(kept, part)
		}
	}
	return append(kept, models.ContentPart{Type: models.ContentPartText, Text: note})
}

// supersededEntryTokens is what a superseded entry costs in the view: its
// stub, or when only its images are replaced the entry without them plus
// its note.
func supersededEntryTokens(entry *models.SessionEntry, by supersededResult) int64 {
	supersession := entry.Tool.Supersession
	if by.images {
		text := supersededImageText(supersession.Action, by.callID)
		images := imageParts(entry.Tool.Result.Content)
		return entry.Tokens - images*estimatedImageTokens + (int64(len(text))+estimatedBytesPerToken-1)/estimatedBytesPerToken
	}
	text := supersededToolText(supersession.Action, by.callID)
	return (int64(len(text))+estimatedBytesPerToken-1)/estimatedBytesPerToken + estimatedEntryFraming
}

// supersededSavings is how many estimated tokens the stub saves on entry.
func supersededSavings(entry *models.SessionEntry, by supersededResult) int64 {
	saved := entry.Tokens - supersededEntryTokens(entry, by)
	if saved < 0 {
		return 0
	}
	return saved
}

// supersededObservationText is the one line an earlier observation's
// pictures render as (R5).
const supersededObservationText = "[Superseded: this picture of the screen was replaced by a later one.]"

// supersededObservations are the observation entries on the path whose
// pictures a later tool result with a picture of their supersession group
// replaced (UserEntry.SupersessionKey names the group): the screen as a
// Run's steps began, once a step brought any newer picture of the screen.
// Like R4 this changes the earlier prompt bytes once, at the first such
// result.
func supersededObservations(entries []*models.SessionEntry) map[string]bool {
	calls := map[string]bool{}
	for _, entry := range entries {
		if entry != nil && entry.Type == models.SessionEntryAssistant && entry.Assistant != nil {
			for _, call := range entry.Assistant.ToolCalls {
				calls[entry.StepID+"\x00"+call.ID] = true
			}
		}
	}
	var superseded map[string]bool
	open := map[string][]string{}
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if entry.Type == models.SessionEntryUser && entry.User != nil && entry.User.Origin == models.UserEntryObservation &&
			entry.User.SupersessionKey != "" && imageParts(entry.User.Content) > 0 {
			group := keyGroup(entry.User.SupersessionKey)
			open[group] = append(open[group], entry.ID)
			continue
		}
		group, ok := pictureGroup(entry)
		if !ok || !calls[entry.StepID+"\x00"+entry.ToolCallID] {
			continue
		}
		for _, id := range open[group] {
			if superseded == nil {
				superseded = map[string]bool{}
			}
			superseded[id] = true
		}
		delete(open, group)
	}
	return superseded
}

// newestObservation is the ID of the last observation entry on the path
// that has a picture, "" when none has.
func newestObservation(entries []*models.SessionEntry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry != nil && entry.Type == models.SessionEntryUser && entry.User != nil &&
			entry.User.Origin == models.UserEntryObservation && imageParts(entry.User.Content) > 0 {
			return entry.ID
		}
	}
	return ""
}
