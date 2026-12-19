// Package connect is the one place that picks a provider. Given a model's
// catalog metadata and credentials it returns that provider's client: the
// adapter a model step is sent through and the endpoint of its API (Step,
// Binding, Client), or a live.Dialer for a live model (Live). It sits above
// the provider packages, so code outside pkg/llm never names a provider. A
// gateway client is not a provider and uses live/relay directly.
package connect
