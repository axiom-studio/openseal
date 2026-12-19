// Package bridge is the wire protocol between a host and the bridge running
// on a person's computer. The server and the client share it,
// so it imports nothing beyond the standard library and stays CGO-free.
//
// The bridge pairs with a device-code flow (DeviceStartRequest, then
// DevicePollRequest until the person confirms the code), then long-polls for
// a Call and answers each with a Result. Every request after pairing is
// signed with the computer's ed25519 key (Sign, Verify).
package bridge

import (
	"encoding/json"
	"net/url"
	"strconv"
	"time"
)

// Folder access.
const (
	AccessRead  = "read"
	AccessWrite = "write"
)

// Pairing statuses of DevicePollResponse.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
)

// CallError codes.
const (
	ErrorOutsideFolder = "outside_folder"
	ErrorNotFound      = "not_found"
	ErrorReadOnly      = "read_only"
	ErrorTooLarge      = "too_large"
	ErrorTimeout       = "timeout"
	ErrorFailed        = "failed"
	// ErrorCancelled is a step the person stopped on their computer before
	// it ran.
	ErrorCancelled = "cancelled"
)

// Timing of the bridge API.
const (
	// LongPollSeconds is how long GET /next waits for a call.
	LongPollSeconds = 25
	// HeartbeatSeconds is how often a bridge whose call slots are all busy
	// sends GET /next?wait=0&claim=false, so the host still sees it online.
	// The server updates last_seen_at and answers 204 without claiming.
	HeartbeatSeconds = 20
)

// PathPrefix is the route prefix of the bridge API on the server; signed
// paths are relative to it, such as /next.
const PathPrefix = "/computer-bridge"

// Bridge API paths, relative to PathPrefix.
const (
	PathDeviceStart = "/device/start"
	PathDevicePoll  = "/device/poll"
	PathNext        = "/next"
	PathResult      = "/result"
	PathDisconnect  = "/disconnect"
	// PathUpload takes one file of a present call; see UploadPath.
	PathUpload = "/upload"
	// PathLoopFrame, PathLoopGrant, PathLoopSteps and PathLoopRelease are a
	// run's steps on this computer (OpLoop): its frame, the model grant,
	// the steps it ran and the end of its lease. Each takes a LoopRequest.
	PathLoopFrame   = "/loop/frame"
	PathLoopGrant   = "/loop/grant"
	PathLoopSteps   = "/loop/steps"
	PathLoopRelease = "/loop/release"
	// PathLoopLiveFallback takes a LoopLiveFallback: the live session of a
	// live run failed, so the run goes on as model steps. The host notes
	// it in the chat; the run's frame and grant are standard from then on.
	PathLoopLiveFallback = "/loop/live-fallback"
	// PathApps takes the computer's installed apps (InstalledApps), sent
	// when the bridge connects and again when they change, so a Run the
	// person starts from it knows what it can open without looking.
	PathApps = "/apps"
)

// InstalledApps are the apps installed on a computer, as its launch op
// finds and opens them.
type InstalledApps struct {
	Apps []InstalledApp `json:"apps"`
}

// InstalledApp is one installed app: the name its menu shows (what launch
// takes), and how the system names it (a desktop file id, a bundle path,
// an AppUserModelID).
type InstalledApp struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

// Limits of InstalledApps: the most apps a computer reports, and the
// longest name or id kept.
const (
	MaxInstalledApps    = 1000
	MaxInstalledAppText = 200
)

// OpLoop offers a run's steps to the computer: Args is a LoopRequest. The
// bridge answers the call at once (taken or not) and runs the steps on its
// own, talking to the PathLoop routes.
const OpLoop = "loop"

// OpLoopMessages hands the steps a computer runs the new messages of
// their run (steering): Args is a remoteloop.Messages. The bridge answers
// it at once; its steps read the messages before their next model call.
const OpLoopMessages = "loop_messages"

// LoopMessagesCallPrefix starts the id of every OpLoopMessages call; the
// rest is the lease id.
const LoopMessagesCallPrefix = "loop-messages:"

// FeatureLoop is what a bridge that can run a run's steps sends in the
// features query parameter of GET /next.
const FeatureLoop = "loop"

// LoopRequest names a run and the computer's lease on its steps.
type LoopRequest struct {
	RunID   string `json:"runId"`
	LeaseID string `json:"leaseId"`
}

// LoopLiveFallback says why a live run's session failed: a live.Error code
// (live_sessions_full, provider_unavailable, ...).
type LoopLiveFallback struct {
	LoopRequest
	Code string `json:"code"`
}

// OpPresent is the one call that is not a machine operation: it hands files
// from the computer into the chat. Its Args are {"paths": [...]}; the bridge
// checks each path, sends each file's bytes with its own signed request to
// UploadPath, and only then posts the Result, a PresentResult. The bytes
// never travel in the Result, which the host keeps as the call's record.
const OpPresent = "present"

// Limits of a present call.
const (
	// MaxPresentFiles is how many files one present call hands over.
	MaxPresentFiles = 10
	// MaxPresentBytes bounds one file: enough for a long PDF, a deck or a
	// photo, and small enough to cross the host's proxies in one request.
	MaxPresentBytes = 50 << 20
	// MaxUploadAge is how old an upload's signature may be when it arrives.
	// A large file on a slow link takes minutes, longer than MaxClockSkew,
	// and a replay gains nothing: the host takes an upload only for its own
	// call while that call waits, and the same bytes again change nothing.
	MaxUploadAge = 15 * time.Minute
)

// HeaderContentSHA256 carries an upload's hex sha256. The signature covers
// it in place of the body, so the host checks who sent the file before
// reading it, and the store refuses bytes that do not match it.
const HeaderContentSHA256 = "X-Openseal-Content-Sha256"

// UploadPath is the signed path of file index of present call callID, such
// as /upload/<call>/0. Both are in the path, not the query, so the signature
// binds the bytes to that call and file.
func UploadPath(callID string, index int) string {
	return PathUpload + "/" + url.PathEscape(callID) + "/" + strconv.Itoa(index)
}

// PresentResult is a present call's result: the files sent, in the order of
// the call's paths.
type PresentResult struct {
	Files []PresentedFile `json:"files"`
}

// PresentedFile is one file a present call sent. Path is where it is on the
// computer, after symlinks; the host names the chat file after the path the
// model asked for.
type PresentedFile struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType"`
}

type DeviceStartRequest struct {
	Name    string `json:"name"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Version string `json:"version"`
	// PublicKey is the computer's ed25519 public key, standard base64.
	PublicKey string `json:"publicKey"`
	// Cwd is where the bridge was paired from; the confirm dialog offers it as
	// the first folder.
	Cwd string `json:"cwd"`
	// MachineID names this machine the same way every time it pairs, so
	// the host replaces the person's earlier pairing of it instead of
	// adding a second computer: a hex sha256 of the system's machine id,
	// never the id itself. Empty when the system has none.
	MachineID string `json:"machineId,omitempty"`
}

type DeviceStartResponse struct {
	DeviceCode string `json:"deviceCode"`
	// UserCode is XXXX-XXXX over A-Z and 2-9 (NewUserCode).
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	// ExpiresIn and Interval are seconds.
	ExpiresIn int `json:"expiresIn"`
	Interval  int `json:"interval"`
}

type DevicePollRequest struct {
	DeviceCode string `json:"deviceCode"`
}

type DevicePollResponse struct {
	// Status is pending, approved, denied or expired.
	Status string `json:"status"`
	// ComputerID is set once, on the poll that first sees approved.
	ComputerID string `json:"computerId,omitempty"`
}

// Folder is one folder the person allowed on a computer. Every path a call
// uses must resolve, after symlinks, inside one of them.
type Folder struct {
	Path string `json:"path"`
	// Access is read or write.
	Access string `json:"access"`
}

// Call is one action the bridge runs. Op is a machine operation
// (workspace.MachineOps) or OpPresent, and Args its input exactly as the openseal.computer
// action got it; the bridge ignores the action's computer argument. Folders
// are the computer's allowed folders at delivery.
type Call struct {
	ID             string          `json:"id"`
	Op             string          `json:"op"`
	Args           json.RawMessage `json:"args"`
	Folders        []Folder        `json:"folders"`
	DeadlineUnixMs int64           `json:"deadlineUnixMs"`
	// Run names the run that made the call, an opaque key: the bridge
	// leaves a picture of the screen out of an input action's result only
	// when that run was already shown the same screen. Empty from a host
	// that doesn't send it; every picture is then sent.
	Run string `json:"run,omitempty"`
}

// Deadline is when the server stops waiting for this call's result.
func (c Call) Deadline() time.Time { return time.UnixMilli(c.DeadlineUnixMs) }

// Result answers a Call: Result holds the op's result when OK (the
// workspace result type of the op, such as workspace.ReadFileResult), Error
// why not.
type Result struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *CallError      `json:"error,omitempty"`
}

// CallError is a failed call. Message is shown to the model, so it says what
// went wrong in plain words and never carries secrets; a machine
// operation's failure carries the same text a chat's would (workspace
// errors).
type CallError struct {
	// Code is outside_folder, not_found, read_only, too_large, timeout,
	// cancelled or failed.
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *CallError) Error() string { return e.Message }
