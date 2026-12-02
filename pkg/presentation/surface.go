// Package presentation defines the portable, declarative contract used when an
// Agent presents rich content in a conversation. The contract deliberately has
// no HTML, JavaScript, iframe, colour, or remote-code escape hatch; hosts render
// the same immutable Artifact bytes on every supported surface.
//
// A Surface is a tree of typed components drawn from a closed catalogue. Every
// component shares one envelope (id, type, summary, title, tone, binding,
// sources, children) and carries one payload whose JSON key equals its type. The
// format ignores what it does not read: unknown keys, payloads of other
// types, children of types that hold none, and components whose type is
// missing or unknown.
package presentation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

const (
	MediaType    = "application/vnd.openseal.surface+json"
	ArtifactType = "interactive_surface"
	Schema       = "openseal.dev/presentation/v2"
)

// Surface-wide limits.
const (
	MaxComponents   = 64        // every component, including nested ones
	MaxDepth        = 3         // top-level components are depth 1
	MaxSurfaceBytes = 64 * 1024 // encoded JSON, html block bodies not counted
	// MaxStoredSurfaceBytes bounds a stored surface: MaxSurfaceBytes plus
	// its html block bodies, of which JSON writes each byte as at most 6.
	MaxStoredSurfaceBytes = MaxSurfaceBytes + 6*MaxHTMLTotalBytes
)

type State string

const (
	StateStreaming State = "streaming"
	StateReady     State = "ready"
)

type Surface struct {
	Schema     string      `json:"schema"`
	Title      string      `json:"title"`
	State      State       `json:"state"`
	Components []Component `json:"components"`
}

// Component is a tagged union. Only the payload belonging to Type is read;
// Validate is the exact semantic gate.
type Component struct {
	ID       string      `json:"id"`
	Type     string      `json:"type"`
	Summary  string      `json:"summary,omitempty"`
	Title    string      `json:"title,omitempty"`
	Tone     Tone        `json:"tone,omitempty"`
	Binding  *Binding    `json:"binding,omitempty"`
	Children []Component `json:"children,omitempty"`
	// Sources name the pages the component's facts came from.
	Sources []Source `json:"sources,omitempty"`

	// Text is the payload of text, caption and (optionally) divider.
	Text       string      `json:"text,omitempty"`
	Chart      *Chart      `json:"chart,omitempty"`
	Diagram    *Diagram    `json:"diagram,omitempty"`
	Form       *Form       `json:"form,omitempty"`
	Table      *Table      `json:"table,omitempty"`
	StatRow    *StatRow    `json:"stat_row,omitempty"`
	Grid       *Grid       `json:"grid,omitempty"`
	Tabs       []Tab       `json:"tabs,omitempty"`
	Actions    []Action    `json:"actions,omitempty"`
	Callout    *Callout    `json:"callout,omitempty"`
	Steps      *Steps      `json:"steps,omitempty"`
	Comparison *Comparison `json:"comparison,omitempty"`
	Timeline   *Timeline   `json:"timeline,omitempty"`
	Image      *ImageBlock `json:"image,omitempty"`
	Gallery    *Gallery    `json:"gallery,omitempty"`
	Choices    *Choices    `json:"choices,omitempty"`
	Checklist  *Checklist  `json:"checklist,omitempty"`
	Quiz       *Quiz       `json:"quiz,omitempty"`

	LabeledImage   *LabeledImage   `json:"labeled_image,omitempty"`
	QuantityVisual *QuantityVisual `json:"quantity_visual,omitempty"`
	Math           *Math           `json:"math,omitempty"`
	Definition     *Definition     `json:"definition,omitempty"`
	Flashcards     *Flashcards     `json:"flashcards,omitempty"`
	BeforeAfter    *BeforeAfter    `json:"before_after,omitempty"`
	Draft          *Draft          `json:"draft,omitempty"`
	Recipe         *Recipe         `json:"recipe,omitempty"`
	Item           *Item           `json:"item,omitempty"`
	Analogy        *Analogy        `json:"analogy,omitempty"`

	Agenda    *Agenda    `json:"agenda,omitempty"`
	Itinerary *Itinerary `json:"itinerary,omitempty"`
	Place     *Place     `json:"place,omitempty"`
	Breakdown *Breakdown `json:"breakdown,omitempty"`
	Progress  *Progress  `json:"progress,omitempty"`
	Poll      *Poll      `json:"poll,omitempty"`
	Explorer  *Explorer  `json:"explorer,omitempty"`
	Routine   *Routine   `json:"routine,omitempty"`
	Tasks     *Tasks     `json:"tasks,omitempty"`
	Agent     *AgentCard `json:"agent,omitempty"`

	Map *Map `json:"map,omitempty"`

	Cards     *Cards     `json:"cards,omitempty"`
	Converter *Converter `json:"converter,omitempty"`

	HTML *HTML `json:"html,omitempty"`
}

type Tone string

const (
	ToneNeutral  Tone = "neutral"
	ToneAccent   Tone = "accent"
	TonePositive Tone = "positive"
	ToneNegative Tone = "negative"
	ToneWarning  Tone = "warning"
	ToneInfo     Tone = "info"
)

// Tones lists every semantic tone. Hosts map tones to design tokens.
var Tones = []Tone{ToneNeutral, ToneAccent, TonePositive, ToneNegative, ToneWarning, ToneInfo}

const opaqueIDPattern = `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`

// Decode parses stored surface bytes and validates their structure. Host
// checks (binding scope, link provenance) belong to publish time and are
// skipped here.
func Decode(raw []byte) (*Surface, error) {
	if len(raw) == 0 || len(raw) > MaxStoredSurfaceBytes {
		return nil, fmt.Errorf("presentation surface must be between 1 byte and %d bytes", MaxStoredSurfaceBytes)
	}
	document, err := surfaceDocument(raw, true)
	if err != nil {
		return nil, fmt.Errorf("decode presentation surface: %w", err)
	}
	if err := checkSchema(document); err != nil {
		return nil, err
	}
	// The stamped fields the schema check set aside are part of the
	// surface, so it is decoded from its full document.
	full, err := surfaceDocument(raw, false)
	if err != nil {
		return nil, fmt.Errorf("decode presentation surface: %w", err)
	}
	fields, ok := full.(map[string]interface{})
	if !ok {
		return nil, &ValidationError{Message: "a presentation surface must be an object"}
	}
	var surface Surface
	if err := decodeDrawn(fields, &surface); err != nil {
		return nil, fmt.Errorf("decode presentation surface: %w", err)
	}
	if _, err := Validate(context.Background(), surface, ValidateOptions{SkipHostChecks: true}); err != nil {
		return nil, err
	}
	return &surface, nil
}

// Encode validates the structure of a surface and returns its canonical bytes.
// Publishing hosts call Validate with their hooks first.
func Encode(surface Surface) ([]byte, error) {
	if _, err := Validate(context.Background(), surface, ValidateOptions{SkipHostChecks: true}); err != nil {
		return nil, err
	}
	return encodeJSON(surface)
}

// encodeJSON encodes value without escaping <, > and &: html bodies keep
// their size, and nothing reads a surface as HTML.
func encodeJSON(value interface{}) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// surfaceBytes is the size of surface's JSON without its html block
// bodies, the size MaxSurfaceBytes bounds.
func surfaceBytes(surface Surface) (int, error) {
	encoded, err := encodeJSON(surface)
	if err != nil {
		return 0, err
	}
	size := len(encoded)
	walk(surface.Components, func(component *Component, _ string, _ int) bool {
		if component.HTML != nil {
			size -= encodedHTMLBytes(component.HTML.HTML)
		}
		return true
	})
	return size, nil
}

// Find returns the component with id anywhere in the surface tree.
func (s Surface) Find(id string) (*Component, bool) {
	var found *Component
	walk(s.Components, func(component *Component, _ string, _ int) bool {
		if component.ID == id {
			found = component
			return false
		}
		return true
	})
	return found, found != nil
}

// walk visits every drawn component depth first, including tab children:
// a component of no known type is left out, and so are the children and
// tabs of a type that holds none. visit returns false to stop.
func walk(components []Component, visit func(component *Component, path string, depth int) bool) {
	var recurse func(list []Component, prefix string, depth int) bool
	recurse = func(list []Component, prefix string, depth int) bool {
		for index := range list {
			component := &list[index]
			spec, known := catalogue[component.Type]
			if !known {
				continue
			}
			path := fmt.Sprintf("%s[%d]", prefix, index)
			if !visit(component, path, depth) {
				return false
			}
			if spec.children.max > 0 && !recurse(component.Children, path+".children", depth+1) {
				return false
			}
			if spec.payload != "tabs" {
				continue
			}
			for tab := range component.Tabs {
				if !recurse(component.Tabs[tab].Children, fmt.Sprintf("%s.tabs[%d].children", path, tab), depth+1) {
					return false
				}
			}
		}
		return true
	}
	recurse(components, "components", 1)
}

// ValidationError names the component and JSON path that failed.
type ValidationError struct {
	Path        string
	ComponentID string
	Message     string
}

func (e *ValidationError) Error() string {
	if e.ComponentID != "" {
		return fmt.Sprintf("%s (component %q): %s", e.Path, e.ComponentID, e.Message)
	}
	if e.Path != "" {
		return e.Path + ": " + e.Message
	}
	return e.Message
}

// Warning is a non-blocking finding from Validate or Lint.
type Warning struct {
	Code        string `json:"code"`
	Path        string `json:"path"`
	ComponentID string `json:"componentId,omitempty"`
	Message     string `json:"message"`
}

// ValidateOptions carries host-supplied checks. A zero value fails closed:
// bindings, links, images and places are rejected unless their hook is
// supplied or SkipHostChecks is set.
type ValidateOptions struct {
	// Bindings confirms that a bound entity exists and is in scope.
	Bindings BindingResolver
	// LinkProvenance confirms that a link URL appeared in this conversation.
	LinkProvenance LinkProvenance
	// Images confirms that an image reference names an image visible from
	// this conversation.
	Images ImageResolver
	// PlaceProvenance confirms that a place id came from find_place in this
	// conversation. Visuals with places are rejected without it.
	PlaceProvenance PlaceProvenance
	// SkipHostChecks skips binding, link provenance, image and place checks,
	// and admits the output-only fields StampPlaces fills in. Use it only
	// for stored content that already passed publish validation and for
	// pre-validation whose host checks run later.
	SkipHostChecks bool
}

type validator struct {
	ctx      context.Context
	opts     ValidateOptions
	warnings []Warning
	surface  Surface
	ids      map[string]*Component
}

func (v *validator) warn(code, path, id, format string, args ...interface{}) {
	v.warnings = append(v.warnings, Warning{Code: code, Path: path, ComponentID: id, Message: fmt.Sprintf(format, args...)})
}

// ruleUniqueComponentIDs is checked by Validate across the whole tree.
const ruleUniqueComponentIDs = "component ids are unique across the visual"

// Validate checks a surface against the v2 contract. It returns non-blocking
// warnings (such as unknown icons) and the first blocking error.
func Validate(ctx context.Context, surface Surface, opts ValidateOptions) ([]Warning, error) {
	fail := func(path, format string, args ...interface{}) ([]Warning, error) {
		return nil, &ValidationError{Path: path, Message: fmt.Sprintf(format, args...)}
	}
	encoded, err := encodeJSON(surface)
	if err != nil {
		return fail("", "encode visual: %v", err)
	}
	if size, _ := surfaceBytes(surface); size > MaxSurfaceBytes {
		return fail("", "the visual is %d bytes of JSON; the limit is %d. Use fewer or smaller components", size, MaxSurfaceBytes)
	}
	document, err := surfaceDocument(encoded, opts.SkipHostChecks)
	if err != nil {
		return fail("", "read visual: %v", err)
	}
	if err := checkSchema(document); err != nil {
		return nil, err
	}
	warnings, failures := inspect(ctx, surface, opts)
	if len(failures) > 0 {
		return nil, failures[0].err
	}
	return warnings, nil
}

// componentFailure is a component that failed a check only Go makes. path
// is the component's own path; err may name a field below it.
type componentFailure struct {
	path string
	err  *ValidationError
}

// inspect makes the checks only Go makes on every drawn component and
// returns each component that fails them: the tree checks (count, depth,
// unique ids) first, then each component's own checks.
func inspect(ctx context.Context, surface Surface, opts ValidateOptions) ([]Warning, []componentFailure) {
	v := &validator{ctx: ctx, opts: opts, surface: surface, ids: map[string]*Component{}}
	var failures []componentFailure
	count, htmlTotal := 0, 0
	walk(surface.Components, func(component *Component, path string, depth int) bool {
		count++
		at, message := path, ""
		if component.HTML != nil {
			if size := len(component.HTML.HTML); size <= MaxHTMLBytes {
				htmlTotal += size
			}
		}
		switch {
		case htmlTotal > MaxHTMLTotalBytes && component.HTML != nil:
			message = ruleHTMLTotal
			htmlTotal -= len(component.HTML.HTML)
		case count > MaxComponents:
			message = fmt.Sprintf("a visual can hold at most %d components including nested ones", MaxComponents)
		case depth > MaxDepth:
			message = fmt.Sprintf("components can nest at most %d levels deep", MaxDepth)
		case v.ids[component.ID] != nil:
			at, message = path+".id", "id is already used by another component"
		}
		if message != "" {
			failures = append(failures, componentFailure{path: path, err: &ValidationError{Path: at, ComponentID: component.ID, Message: message}})
			return true
		}
		v.ids[component.ID] = component
		return true
	})
	walk(surface.Components, func(component *Component, path string, _ int) bool {
		if err := v.component(*component, path); err != nil {
			failures = append(failures, componentFailure{path: path, err: &ValidationError{Path: path, ComponentID: component.ID, Message: err.Error()}})
		}
		return true
	})
	return v.warnings, failures
}

func (v *validator) component(c Component, path string) error {
	spec := catalogue[c.Type]
	if c.Binding != nil {
		if err := v.binding(*c.Binding); err != nil {
			return fmt.Errorf("binding: %w", err)
		}
	}
	if err := validateSources(c.Sources); err != nil {
		return err
	}
	if spec.validate == nil {
		return nil
	}
	return spec.validate(v, c, path)
}
