// Package llm renders a model step for a provider's API and reads the
// streamed reply back: a models.ModelStepRequest in, an OpenAI Responses,
// Chat Completions or Anthropic Messages request out, and the provider's
// stream turned into the step's assistant entry (models.ModelStepResult).
//
// It holds everything a step's call needs that does not depend on who
// sends it: the system prompt, entry rendering and reasoning replay, prompt
// cache keys, output caps, in-step corrections, retries and the provider
// failure codes. The caller names the endpoint and credential (Binding,
// or a Credential a host issued) and the HTTP client; Client.Step runs a
// step with them. Atlas runs its hosted steps with RunStep and its own
// transport; a desktop runs a Run's steps with Client against the model
// gateway, so both send the same request.
package llm
