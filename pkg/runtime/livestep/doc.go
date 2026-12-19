// Package livestep runs a remote Run's model steps on one open live model
// session (llm/live) instead of one model call per step.
//
// It sits beside remoteloop, not inside it: remoteloop.Driver stays the
// one loop (journal, recorder, inbox, hand-back) and takes a Host here as
// its agentrun.StepHost, exactly where a computer's standard provider
// would go. remoteloop does not know live sessions exist, and nothing in
// this package records, journals or decides what runs.
//
// A Conversation is a live session as the Runs of one chat share it: the
// session's seed (Config, from the first Run's frame), what of the chat
// it has seen, and the model's responses as rounds (its tool calls and
// text up to response done). Rounds that come before any Run takes them
// (the person spoke into a warm session before the Run's lease and frame
// arrived) wait in the Conversation; nothing runs until a Host takes
// them.
//
// A Host is one Run's step host over the Conversation. Each step sends
// the session only what it has not seen of the step's rendered request:
// the results of the calls the session made, the newest picture, and
// words it did not hear; then, on a model with manual turns, ends the
// turn. It then returns the session's next round as an ordinary model
// step result. It branches only on live.Caps.
package livestep
