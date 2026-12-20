// Package remoteloop runs the hot path of a Run's steps away from the host:
// model call, tool calls, next model call, on another machine (a person's
// own computer) while the host stays the Run's authority.
//
// The host's step Producer offers the Run's step as a Frame: the prepared
// model request, the session path the step renders, the tools the remote
// may run and what the host's policy lets it run without asking. Once the
// remote takes it the step is handed off (agentrun.StepsHandedOff) and the
// Run waits on the remote's lease. The remote Driver makes each step's
// model call with the same rendering (modelstep.Producer), runs a step's
// calls only when it may run all of them itself, journals each Step before
// anything else and hands it to a write-behind Recorder. With
// Driver.Starts a call starts as soon as its streamed arguments are
// complete (Stream); a step that ran something that way is the remote's,
// whatever becomes of the rest of its response. The host's Keeper
// checks each recorded step against the frame and stores it straight into
// the Run's session log, step row and action calls, as the loop would have
// recorded it. A step the remote may not run is handed back before any of
// it ran; when the lease ends the host wakes the Run, which resumes from
// its log: a final reply through the usual final path, a handed-back
// step's calls through the host's own policy and approvals. A step the
// remote already acted on when the lease ended (the lease ran out) still
// reaches the log (Keeper.KeepLate) while the Run has not moved past it, so
// the Run's model sees what happened on the remote.
//
// A new message for the Run does not end the lease: the host sends it to
// the remote (Messages), whose next step reads it (Driver.Inbox) and
// carries it, and the Keeper keeps it as the user entry before that step,
// moving the Run's intervention cursor in the same write. A message no step
// read is the Run's to read when it wakes.
package remoteloop
