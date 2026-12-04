package agentrun

// SpokenUpdates is the opening-update policy of a spoken Run: a call or
// meeting turn, where the person hears nothing until the Agent speaks. When
// the Run's first model step calls tools, the short sentence the model wrote
// before those calls is said to the person at once, as the Run's
// turn.commentary, instead of after every tool the answer needs. That
// sentence is then not also the step's activity label, so it is heard once.
//
// The spoken-turn module (spokenturn) attaches the policy and owns the
// prompt wording that asks for the sentence; the loop applies the policy
// when it records the step (runloop). Typed chats and external channels
// carry no policy: their first step's lead text is narration like any
// other step's.
type SpokenUpdates struct {
	// MaxChars bounds an opening update, in UTF-16 code units as the chat
	// and call clients count text. Longer lead text is not a short
	// acknowledgement; it stays the step's narration.
	MaxChars int
}

// DefaultSpokenUpdates is the policy of a spoken Run. MaxChars is the longest
// update a HelloSeal call takes as one spoken line.
func DefaultSpokenUpdates() SpokenUpdates { return SpokenUpdates{MaxChars: 280} }
