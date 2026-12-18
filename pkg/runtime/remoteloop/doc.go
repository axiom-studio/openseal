// Package remoteloop runs the hot path of a Run's steps away from the host:
// model call, tool calls, next model call, on another machine (a person's
// own computer) while the host's run loop stays the Run's authority.
//
// The host's loop offers the Run's first step as a Frame: the prepared model
// request and the session path the step renders. The remote Driver makes
// each step's model call with the same rendering (modelstep.Producer), runs
// the calls it may run itself, journals each Step before anything else and
// hands it to a write-behind Recorder. On the host, Producer is the Run's
// step producer: it returns each recorded Step's model output instead of
// calling the model, and falls back to its inner producer once the remote
// handed the Run back or its lease ended. The host adopts the recorded
// results when it runs the calls (its own policy, approvals and records
// apply), so everything after the model call is the host's as before.
package remoteloop
