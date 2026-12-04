package agentrun

// SpokenUpdates is the update policy of a spoken Run: a call or meeting
// turn, where the person hears nothing until the Agent speaks. When a model
// step of the Run calls tools, the short sentence the model wrote before
// those calls is said to the person at once, as a turn.commentary event of
// its own (its own event id), instead of after every tool the answer needs.
// That sentence is then not also the step's activity label, so it is heard
// once. Every step may speak one: the opening "On it.", and later what the
// Agent tells the person while its subagents work.
//
// The spoken-turn module (spokenturn) attaches the policy and owns the
// prompt wording that asks for the sentence; the loop applies the policy
// when it records the step (runloop). Typed chats and external channels
// carry no policy: their lead text is narration.
type SpokenUpdates struct {
	// MaxChars bounds a spoken update, in UTF-16 code units as the chat
	// and call clients count text. Longer lead text is not a short spoken
	// line; it stays the step's narration.
	MaxChars int
}

// DefaultSpokenUpdates is the policy of a spoken Run. MaxChars is the
// longest update a HelloSeal call takes as one spoken line.
func DefaultSpokenUpdates() SpokenUpdates { return SpokenUpdates{MaxChars: 280} }
