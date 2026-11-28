package main

import (
	"cmp"
	"encoding/json"
	"slices"
)

// Pages (eria-ui-app PLAN §5.000): each belongs to one configuration (terminal
// profile) and is sent only to the terminals that show it; kept by auth (AUTH-DESIGN §3.6), served by the relay. A page is a flat list of functions,
// rendered by the theme, aspect and layout chosen at its creation (fixed
// from then on: another look means another page).

type Page struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Theme    string          `json:"theme"`   // "" = Base; fixed at creation
	Aspect   string          `json:"aspect"`  // one of the theme's aspects; fixed at creation
	Layout   string          `json:"layout"`  // a page type of the theme, or a Base layout; fixed at creation
	Version  int             `json:"version"` // +1 at each save, checked against conflicts
	Elements []Element       `json:"elements"`
	Options  json.RawMessage `json:"options"` // {<theme>: {…}}
	// The terminal profile it belongs to (eria-auth termprofiles.go); fixed at creation.
	TerminalProfile string `json:"terminalProfile"`
}

// TerminalProfile is a set of pages with its start page, one theme and
// aspect, for one format of screen; the admin gives terminals one (eria-auth).
type TerminalProfile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Format   string `json:"format"`
	Theme    string `json:"theme"`
	Aspect   string `json:"aspect"`
	HomePage string `json:"homePage"`
	Role     string `json:"role"` // personal, room, shared, task (CONTEXT-PAGES-DESIGN §4.1)
}

// Element is one function of a page; its fields depend on its type.
type Element struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"` // service | property | action | event | app
	Thing      string          `json:"thing,omitempty"`
	Capability string          `json:"capability,omitempty"` // service
	Name       string          `json:"name,omitempty"`       // property, action, event or app data
	Input      json.RawMessage `json:"input,omitempty"`      // fixed action input
	Label      string          `json:"label,omitempty"`
	Hidden     bool            `json:"hidden,omitempty"`
	Widget     string          `json:"widget,omitempty"` // forced widget tag
	Options    json.RawMessage `json:"options,omitempty"`
}

// PageRef is what the resource manifest lists.
type PageRef struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// defaultProfile is the configuration of a terminal without one, and of a page
// saved before configurations.
const defaultProfile = "default"

// seenConfigs is what a connection may read of the configurations: its
// terminal's; a parent (level 1) the names of the others, and the pages of the
// one they chose to show on this terminal. ERIA Admin reads them all from auth.
type seenConfigs struct {
	list     bool            // every configuration's card, without its pages
	profiles map[string]bool // configurations whose pages are sent
}

func (v seenConfigs) has(profile string) bool {
	return v.profiles[cmp.Or(profile, defaultProfile)]
}

// cards keeps the configurations this connection may see.
func (v seenConfigs) cards(all []TerminalProfile) []TerminalProfile {
	if v.list {
		return all
	}
	return slices.DeleteFunc(slices.Clone(all), func(p TerminalProfile) bool { return !v.has(p.ID) })
}
