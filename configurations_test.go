package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Each terminal gets the pages of its configuration only; a parent (level 1)
// the names of the others, and their pages once shown.
func TestConfigurations(t *testing.T) {
	fa := newFakeAuth(t)
	fa.config = Config{Version: 2,
		TerminalProfiles: []TerminalProfile{{ID: "default", Format: "desktop"}, {ID: "tab", Format: "tablet"}},
		Terminals: []TerminalScreen{
			{ID: "salon", Screen: "tablet", TerminalProfile: "tab"},
			{ID: "bureau", DetectedScreen: "desktop"},
		},
		Pages: []Page{{ID: "home", Version: 1}, {ID: "wall", Version: 1, TerminalProfile: "tab"}},
	}
	fa.sync()
	registry := NewRegistry(nil)
	srv := httptest.NewServer(newMux(&Channel{hub: NewHub(registry), auth: fa.client, registry: registry}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/ws"

	dial := func(token string) *testApp {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Authorization": {"Bearer " + token}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		a := &testApp{t: t, conn: conn}
		a.push("welcome")
		return a
	}
	// The ids of a push's pages and of its configurations.
	ids := func(push map[string]any, key string) []string {
		out := []string{}
		for _, v := range push[key].([]any) {
			out = append(out, v.(map[string]any)["id"].(string))
		}
		slices.Sort(out)
		return out
	}
	check := func(who string, push map[string]any, pages, profiles []string) {
		t.Helper()
		if got := ids(push, "pages"); !slices.Equal(got, pages) {
			t.Errorf("%s pages = %v, want %v", who, got, pages)
		}
		if got := ids(push, "terminalProfiles"); !slices.Equal(got, profiles) {
			t.Errorf("%s configurations = %v, want %v", who, got, profiles)
		}
	}

	// The wall tablet: its own configuration, nothing of the desktop's.
	salon := dial(fa.token("salon", "", 9, time.Hour))
	check("tablet", salon.push("resources"), []string{"wall"}, []string{"tab"})
	if r := salon.call("page", map[string]any{"value": "home"}); errType(r) != failRefused {
		t.Errorf("tablet reads another configuration's page = %v, want refused", r)
	}
	if r := salon.call("showProfile", map[string]any{"value": "default"}); errType(r) != failRefused {
		t.Errorf("showProfile at level 9 = %v, want refused", r)
	}

	// A parent on the desktop: every name, the tablet's pages once shown.
	bureau := dial(fa.token("bureau", "profil:3", 1, 5*time.Minute))
	check("parent", bureau.push("resources"), []string{"home"}, []string{"default", "tab"})
	if r := bureau.call("showProfile", map[string]any{"value": "tab"}); r["result"] != true {
		t.Fatalf("showProfile = %v", r)
	}
	check("parent showing", bureau.push("resources"), []string{"home", "wall"}, []string{"default", "tab"})
	if r := bureau.call("page", map[string]any{"value": "wall"}); r["error"] != nil {
		t.Errorf("shown page = %v", r)
	}
	bureau.call("showProfile", map[string]any{"value": ""})
	check("parent back", bureau.push("resources"), []string{"home"}, []string{"default", "tab"})
}
