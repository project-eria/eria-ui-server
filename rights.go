package main

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/project-eria/go-wot/auth"
	"github.com/project-eria/go-wot/auth/authz"
	"github.com/project-eria/go-wot/auth/tables"
	zlog "github.com/rs/zerolog/log"
)

// Rights at the relay (AUTH-DESIGN §3.6). read, write and invoke go to the
// Thing with the app's token: the Thing decides. The relay reads the TDs and
// follows the observations with its own service token, then applies the
// same decision (authz) to each app's token before passing a value on. It
// also uses it to tell the app what it may do (Can), display only.

const domainRelayToken = "eria-relay-token-v1"

// serviceToken is the relay's own token for a Thing (its DNS-SD instance),
// "" for the coordinator; "" when auth gives none, and in tests.
var serviceToken = func(thing string) string { return "" }

func setBearer(h http.Header, token string) {
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
}

type rights struct {
	key *ecdsa.PrivateKey // the relay's certificate key: proves its token requests

	mu         sync.Mutex
	tokens     map[string]heldToken // by Thing, "" for the coordinator
	refresh    sync.Mutex           // one service token request at a time
	tablesOnce sync.Once
	held       *tables.Tables
}

type heldToken struct {
	token            string
	iat, exp, failed time.Time
}

// ServiceToken returns the relay's token for thing (§4.7 step 4e: a Thing
// can't replay it at the others), "" for the coordinator's, renewed at 2/3 of its
// life like the apps' tokens: its grants follow the Thing's rooms, so a room
// changed by the admin is seen within a few minutes. A valid token never
// waits for a renewal in progress; a failure is retried after 30 s (a Thing
// auth doesn't know yet).
// ponytail: one renewal at a time across the Things (a few ms on the LAN),
// a push from auth when the grants change if the minutes matter.
func (a *AuthClient) ServiceToken(thing string) string {
	if a.rights.key == nil {
		return ""
	}
	h := a.heldToken(thing)
	// A token still valid doesn't wait for a renewal in progress.
	if a.renewable(h) && (a.rights.refresh.TryLock() || a.waitRefresh(h)) {
		if h = a.heldToken(thing); a.renewable(h) { // not renewed while waiting
			if t, err := a.newServiceToken(thing); err == nil {
				h = t
			} else {
				zlog.Warn().Err(err).Str("thing", thing).Msg("[rights] no service token")
				h.failed = a.now()
			}
			a.rights.mu.Lock()
			a.rights.tokens[thing] = h
			a.rights.mu.Unlock()
		}
		a.rights.refresh.Unlock()
	}
	if !a.now().Before(h.exp) {
		return ""
	}
	return h.token
}

// waitRefresh takes the renewal lock for an expired token; a valid one
// is served as is.
func (a *AuthClient) waitRefresh(h heldToken) bool {
	if a.now().Before(h.exp) {
		return false
	}
	a.rights.refresh.Lock()
	return true
}

func (a *AuthClient) heldToken(thing string) heldToken {
	a.rights.mu.Lock()
	defer a.rights.mu.Unlock()
	return a.rights.tokens[thing]
}

// renewable: past 2/3 of its life, and no failure in the last 30 s.
func (a *AuthClient) renewable(h heldToken) bool {
	now := a.now()
	return !now.Before(h.iat.Add(h.exp.Sub(h.iat)*2/3)) && now.After(h.failed.Add(30*time.Second))
}

func (a *AuthClient) newServiceToken(thing string) (heldToken, error) {
	var ch struct{ Challenge string }
	if _, err := a.call(http.MethodPost, "/v1/relay/challenge", "", nil, &ch); err != nil {
		return heldToken{}, err
	}
	hash := sha256.Sum256([]byte(ch.Challenge + domainRelayToken))
	r, s, err := ecdsa.Sign(rand.Reader, a.rights.key, hash[:])
	if err != nil {
		return heldToken{}, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	var out struct{ Token string }
	body := map[string]any{"challenge": ch.Challenge, "sig": sig, "thing": thing}
	if _, err := a.call(http.MethodPost, "/v1/relay/token", "", body, &out); err != nil {
		return heldToken{}, err
	}
	c, err := a.Authenticate(out.Token)
	if err != nil {
		return heldToken{}, err
	}
	return heldToken{token: out.Token, iat: time.Unix(c.Iat, 0), exp: time.Unix(c.Exp, 0)}, nil
}

// tables holds the signed tables of the observed Things (go-wot
// auth/tables): fetched again every 30 s, forgotten when auth has none. No
// age limit: without auth the relay gets no service token within 5 minutes,
// its observations close at the expiry of the last one (step 6b), and it
// falls back on reads with each app's token, decided by the Things. A stale
// table serves it no longer than that.
func (a *AuthClient) tables() *tables.Tables {
	a.rights.tablesOnce.Do(func() {
		a.rights.held = &tables.Tables{Fetch: a.fetchTable, Aud: a.aud, Now: a.now,
			Keys: func() auth.KeyLookup {
				a.mu.RLock()
				defer a.mu.RUnlock()
				return a.keys
			}}
	})
	return a.rights.held
}

// Table returns the signed table held for a Thing. A stale one is fetched
// again in the background, unless wait: then now. No table: everything None.
func (a *AuthClient) Table(thing string, wait bool) auth.Doc {
	doc, _ := a.tables().Table(thing, wait)
	return doc
}

func (a *AuthClient) fetchTable(thing string) (string, error) {
	var out struct{ Doc string }
	status, err := a.call(http.MethodGet, "/v1/tables/"+url.PathEscape(thing), "", nil, &out)
	if status == http.StatusNotFound {
		return "", tables.ErrNoTable
	}
	return out.Doc, err
}

// Decide is the decision of a Thing, run by the relay for an app's token.
func (a *AuthClient) Decide(token, thing string, f authz.Function, wait bool) authz.Decision {
	a.mu.RLock()
	keys, revoked := a.keys, a.revoked
	a.mu.RUnlock()
	r := authz.Request{Mode: authz.Normal, Verifier: authz.Relay, Token: token, Keys: keys, Aud: a.aud, Now: a.now()}
	return a.tables().Decide(r, &revoked, thing, f, wait)
}

// --- Rate limit (G40) ---

// bucket is a token bucket: perSecond, up to burst.
type bucket struct {
	mu        sync.Mutex
	tokens    float64
	last      time.Time
	perSecond float64
	burst     float64
}

func newBucket(perSecond, burst float64) *bucket {
	return &bucket{tokens: burst, last: time.Now(), perSecond: perSecond, burst: burst}
}

func (b *bucket) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.perSecond)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
