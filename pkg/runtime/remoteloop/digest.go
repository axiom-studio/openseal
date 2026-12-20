package remoteloop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/axiom-studio/openseal/pkg/models"
)

// Digests say what a frame's model call reads, in four parts, so a remote
// that predicted a Run's frame (Template.Next) and the host that rendered it
// can tell whether the remote's model call read what the host's would
// have. Each is a SHA-256 of canonical JSON (hex).
type Digests struct {
	// Rules: the prepared request without its run's ids, entries and tools
	// (system, model, credential, routing, output cap, definition).
	Rules string `json:"rules"`
	// Tools: the request's tools, the frame's actions and whether the model
	// takes pictures.
	Tools string `json:"tools"`
	// History: the path's entries from before the Run (earlier messages,
	// steps and notes) and its compaction.
	History string `json:"history"`
	// Head: the Run's own entries at its start (its run context and the
	// message it answers).
	Head string `json:"head"`
}

// Complete reports whether every part is set.
func (d Digests) Complete() bool {
	return d.Rules != "" && d.Tools != "" && d.History != "" && d.Head != ""
}

// Differ names the parts in which d and other differ, in a fixed order;
// none when they are equal.
func (d Digests) Differ(other Digests) []string {
	var parts []string
	for _, part := range []struct {
		name string
		a, b string
	}{{"rules", d.Rules, other.Rules}, {"tools", d.Tools, other.Tools}, {"history", d.History, other.History}, {"head", d.Head, other.Head}} {
		if part.a != part.b {
			parts = append(parts, part.name)
		}
	}
	return parts
}

// FrameDigests are frame's digests. Only what the model reads counts: the
// policy fields (Self, Folders, ApprovalMode, ReviewChanges) do not shape
// the model call, and a remote runs no call of a predicted frame before it
// adopts the host's, so its calls always run under the host's policy.
func FrameDigests(frame *Frame) (Digests, error) {
	if frame == nil {
		return Digests{}, errors.New("no frame to digest")
	}
	rules := frame.Request
	rules.RunID, rules.StepID, rules.Attempt, rules.Entries, rules.Tools = "", "", 0, nil, nil
	tools := struct {
		Tools      []models.ModelStepTool `json:"tools"`
		Actions    []ToolAction           `json:"actions"`
		ImageInput bool                   `json:"imageInput"`
	}{frame.Request.Tools, frame.Actions, frame.ImageInput}
	var history, head []entryView
	for _, entry := range frame.Path.Entries {
		if entry == nil {
			continue
		}
		if entry.RunID == frame.RunID {
			head = append(head, viewOf(entry))
			continue
		}
		history = append(history, viewOf(entry))
	}
	var compaction *entryView
	if frame.Path.Compaction != nil {
		view := viewOf(frame.Path.Compaction)
		compaction = &view
	}
	var d Digests
	var err error
	if d.Rules, err = digestOf(rules); err != nil {
		return Digests{}, err
	}
	if d.Tools, err = digestOf(tools); err != nil {
		return Digests{}, err
	}
	if d.History, err = digestOf(struct {
		Compaction *entryView  `json:"compaction,omitempty"`
		Entries    []entryView `json:"entries"`
	}{compaction, history}); err != nil {
		return Digests{}, err
	}
	if d.Head, err = digestOf(head); err != nil {
		return Digests{}, err
	}
	return d, nil
}

// entryView is a session entry as the model reads it: no ids, sequences,
// run or step, timestamps, revisions, token estimates, usage or note data,
// which differ between the host's copy and a remote's without changing what
// the model reads.
type entryView struct {
	Type        models.SessionEntryType  `json:"type"`
	State       models.ToolEntryState    `json:"state,omitempty"`
	ToolCallID  string                   `json:"toolCallId,omitempty"`
	User        *userView                `json:"user,omitempty"`
	Assistant   *assistantView           `json:"assistant,omitempty"`
	Tool        *toolView                `json:"tool,omitempty"`
	Compaction  *models.CompactionEntry  `json:"compaction,omitempty"`
	Note        *noteView                `json:"note,omitempty"`
	ModelChange *models.ModelChangeEntry `json:"modelChange,omitempty"`
}

type userView struct {
	Origin          models.UserEntryOrigin `json:"origin"`
	GoalKind        string                 `json:"goalKind,omitempty"`
	Author          models.SessionAuthor   `json:"author"`
	Content         []models.ContentPart   `json:"content"`
	MessageID       string                 `json:"messageId,omitempty"`
	SupersessionKey string                 `json:"supersessionKey,omitempty"`
}

type assistantView struct {
	Provider   models.ModelStepProvider `json:"provider"`
	Model      string                   `json:"model"`
	Text       string                   `json:"text,omitempty"`
	ToolCalls  []models.ModelToolCall   `json:"toolCalls,omitempty"`
	Native     *models.AssistantNative  `json:"native,omitempty"`
	StopReason models.ModelStopReason   `json:"stopReason"`
}

type toolView struct {
	Name           string                   `json:"name"`
	Arguments      json.RawMessage          `json:"arguments"`
	ArgumentsError string                   `json:"argumentsError,omitempty"`
	Result         *models.ToolResult       `json:"result,omitempty"`
	Supersession   *models.ToolSupersession `json:"supersession,omitempty"`
	SurfacedTools  []models.SurfacedTool    `json:"surfacedTools,omitempty"`
}

type noteView struct {
	Kind models.NoteKind `json:"kind"`
	Text string          `json:"text"`
}

func viewOf(entry *models.SessionEntry) entryView {
	view := entryView{Type: entry.Type, State: entry.State, ToolCallID: entry.ToolCallID, Compaction: entry.Compaction, ModelChange: entry.ModelChange}
	if u := entry.User; u != nil {
		view.User = &userView{Origin: u.Origin, GoalKind: u.GoalKind, Author: u.Author, Content: u.Content, MessageID: u.MessageID, SupersessionKey: u.SupersessionKey}
	}
	if a := entry.Assistant; a != nil {
		view.Assistant = &assistantView{Provider: a.Provider, Model: a.Model, Text: a.Text, ToolCalls: a.ToolCalls, Native: a.Native, StopReason: a.StopReason}
	}
	if t := entry.Tool; t != nil {
		view.Tool = &toolView{Name: t.Name, Arguments: t.Arguments, ArgumentsError: t.ArgumentsError, Result: t.Result, Supersession: t.Supersession, SurfacedTools: t.SurfacedTools}
	}
	if n := entry.Note; n != nil {
		view.Note = &noteView{Kind: n.Kind, Text: n.Text}
	}
	return view
}

// digestOf hashes value's canonical JSON: encoded, decoded and encoded
// again, so object keys are sorted and raw JSON (tool arguments, which a
// store may give back reformatted) is compact, the same bytes on both sides.
func digestOf(value interface{}) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var plain interface{}
	if err := decoder.Decode(&plain); err != nil {
		return "", err
	}
	if data, err = json.Marshal(plain); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
