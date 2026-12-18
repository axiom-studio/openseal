package client

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/computer/wake"
)

// A poll that hangs on a connection that died while the computer slept is
// dropped on wake and the bridge polls again at once, not after its
// timeout.
func TestServePollsAgainAtOnceOnWake(t *testing.T) {
	polls := make(chan struct{}, 8)
	release := make(chan struct{})
	var held atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls <- struct{}{}
		if held.CompareAndSwap(false, true) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	defer close(release)
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	api := NewAPI(server.URL, "computer-1", key)
	watcher := wake.New()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, api, ServeOptions{Wake: watcher}) }()

	<-polls
	watcher.Woke()
	select {
	case <-polls:
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge did not poll again after waking")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve = %v", err)
	}
}
