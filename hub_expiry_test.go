package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/project-eria/go-wot/protocolWebSocket"
)

// A Thing closes an observation at the expiry of the token: the relay comes
// back at once, without the wait of a lost upstream, or an event sent
// meanwhile would be lost.
func TestBackAtOnceAfterTokenExpiry(t *testing.T) {
	old := retryMin
	retryMin = 400 * time.Millisecond
	lasted := retryMin + 100*time.Millisecond // read here: the handlers outlive the test's own use of retryMin

	connected, ended := make(chan time.Time, 4), make(chan time.Time, 4)
	upgrader := websocket.Upgrader{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		connected <- time.Now()
		time.Sleep(lasted) // a socket that lasted
		c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(protocolWebSocket.CloseTokenExpired, "token expired"), time.Now().Add(time.Second))
		ended <- time.Now()
	}))
	defer up.Close()

	registry := NewRegistry(nil)
	registry.things["urn:test"] = &thingEntry{seen: time.Now(), td: TD{ID: "urn:test",
		Events: map[string]Event{"ring": {Forms: []Form{{Href: "ws" + strings.TrimPrefix(up.URL, "http") + "/ring", Op: []any{"subscribeevent"}}}}}}}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		NewHub(registry).keepFollowing(ctx, feedKey{Thing: "urn:test", Kind: kindEvent, Name: "ring"})
		close(stopped)
	}()
	// keepFollowing reads retryMin: it is put back only once it has returned
	defer func() {
		cancel()
		<-stopped
		retryMin = old
	}()

	<-connected
	end := <-ended
	select {
	case again := <-connected:
		if gap := again.Sub(end); gap > retryMin/2 {
			t.Fatalf("back %s after the close: it waited", gap)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never came back")
	}
}
