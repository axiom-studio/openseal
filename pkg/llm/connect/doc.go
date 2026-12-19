// Package connect is where a model's provider is chosen: given a model's
// catalog metadata and credentials it returns the provider's client, so
// nothing else branches on the provider. Live models get a live.Dialer
// (Live). A gateway client is not a provider and uses live/relay directly.
package connect
