package agentrun

import "github.com/axiom-studio/openseal/pkg/models"

// SpeakFirst is the opening-update policy of a Run a person is waiting on
// (every Agent chat Run, typed or spoken). When the Run's first model step
// calls tools, the short sentence the model wrote before those calls is said
// to the person at once, as the Run's turn.commentary: a chat shows it as an
// update above the reply, a call speaks it, an external channel posts it.
// The person hears or reads something after one model step instead of after
// every tool the answer needs. That sentence is then not also the step's
// activity label, so it appears once.
//
// The loop applies the policy when it records the step (runloop); the
// policy's system section asks the model for the sentence.
type SpeakFirst struct {
	// MaxChars bounds an opening update, in UTF-16 code units as the chat
	// and call clients count text. Longer lead text is not a short
	// acknowledgement; it stays the step's narration.
	MaxChars int
}

// DefaultSpeakFirst is the policy of an Agent chat Run. MaxChars is the
// longest update the HelloSeal chat and call take as one spoken line.
func DefaultSpeakFirst() SpeakFirst { return SpeakFirst{MaxChars: 280} }

// The speak_first system section. It is static, so the prompt prefix stays
// cacheable.
const (
	speakFirstSectionID    = "speak_first"
	speakFirstSectionTitle = "Speak first"
	speakFirstSectionText  = "When you need tools before you can answer, start your first response with one short sentence to the person that says what you are about to do, in your own voice, then make the tool calls in that same response. " +
		"It reaches them at once, before any tool runs, so it is your opening update: do not also send one with turn_report_progress, and do not repeat it in your answer. " +
		"Say only what you will do, never a result you do not have yet. When you can answer without tools, just answer."
)

// Attach puts the policy and its system section on binding.
func (p SpeakFirst) Attach(binding *TurnRunnerBinding) {
	if binding == nil {
		return
	}
	policy := p
	binding.SpeakFirst = &policy
	binding.Prompt.Sections = append(binding.Prompt.Sections, models.ModelStepSystemSection{
		ID: speakFirstSectionID, Title: speakFirstSectionTitle, Text: speakFirstSectionText,
	})
}
