package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-identity"
)

const desktopPanelTicketLifetime = 5 * time.Minute

// The shared routes use k to distinguish navigations from API calls. In the
// desktop browser the session header and the bound account provide authority. This
// marker carries none and may safely appear in navigation URLs.
const desktopPanelRouteKey = "panel"

type desktopPanelWindowKey struct{}

// Leave every explicitly selected developer, native or alternate-runtime
// mode on its existing path. A desktop launcher may request a start page.
func useDesktopPanel(open bool, flags []string, arguments int) bool {
	if !open || arguments != 0 {
		return false
	}
	for _, flag := range flags {
		if flag != "page" && flag != "operation" && flag != "quiet" {
			return false
		}
	}
	return true
}

type desktopPanelAccess struct {
	host, path, landing string
	uid                 int
	expires             time.Time
	clock               func() time.Time
	peer                func(*http.Request) (identity.User, error)
	session             string
	mu                  sync.Mutex
	ticket              string
	redeemed            bool
}

func newDesktopPanelAccess(host string, run *panelRun, uid int, peer func(*http.Request) (identity.User, error)) *desktopPanelAccess {
	return &desktopPanelAccess{
		host: host, path: run.start.path, uid: uid, peer: peer,
		landing: withStartOperation(keyedPanelURL(host, run.start.path, desktopPanelRouteKey), run.start),
		clock:   time.Now, expires: time.Now().Add(desktopPanelTicketLifetime),
		ticket: desktopPanelSecret(), session: desktopPanelSecret(),
	}
}

func desktopPanelSecret() string {
	var key [32]byte
	// crypto/rand.Read always fills its buffer and terminates the process if
	// the operating system's random source fails.
	rand.Read(key[:]) //unchecked: Go 1.26 always fills this buffer or terminates
	return hex.EncodeToString(key[:])
}

func (a *desktopPanelAccess) openingURL() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	u := neturl.URL{Scheme: "http", Host: a.host, Path: a.path, RawQuery: neturl.Values{"t": {a.ticket}}.Encode()}
	return u.String()
}

func (a *desktopPanelAccess) redeem(ticket string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ticket == "" || !a.clock().Before(a.expires) || subtle.ConstantTimeCompare([]byte(ticket), []byte(a.ticket)) != 1 {
		return false
	}
	a.ticket = ""
	a.redeemed = true
	return true
}

func (a *desktopPanelAccess) opened() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.redeemed
}

//go:embed static/panel-desktop.js
var desktopPanelBootstrapScript string

type desktopPanelStart struct {
	Session string `json:"session"`
	Landing string `json:"landing"`
}

// An unauthenticated document contains only this compiled shell. The one-time
// exchange includes the freshly issued session for this tab's storage. Every
// subsequent navigation fetches its real document with the session header.
func serveDesktopPanelBootstrap(w http.ResponseWriter, start *desktopPanelStart) {
	config, err := json.Marshal(start)
	if err != nil {
		http.Error(w, "The Panel cannot open", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	//unchecked: a failed write means the browser has already gone
	io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>OpenAbstractions Panel</title></head><body>`+
		`<p id="desktop-panel-status" role="status">Opening OpenAbstractions Panel…</p>`+
		`<script type="application/json" id="desktop-panel-start">`+string(config)+`</script><script>`+desktopPanelBootstrapScript+`</script></body></html>`)
}

func desktopPanelDocumentRequest(r *http.Request) bool {
	mode, dest := r.Header.Values("Sec-Fetch-Mode"), r.Header.Values("Sec-Fetch-Dest")
	return r.Method == http.MethodGet && len(mode) == 1 && mode[0] == "navigate" && len(dest) == 1 && dest[0] == "document"
}

func (a *desktopPanelAccess) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origin := "http://" + a.host
		origins := r.Header.Values("Origin")
		site := r.Header.Get("Sec-Fetch-Site")
		if r.Host != a.host || len(origins) > 1 || len(origins) == 1 && origins[0] != origin ||
			len(r.Header.Values("Sec-Fetch-Site")) != 1 || site != "none" && site != "same-origin" {
			http.Error(w, "Panel origin required", http.StatusForbidden)
			return
		}
		peer, err := a.peer(r)
		if err != nil || peer.Kind != "posix" || peer.UID < 0 || peer.UID != a.uid || peer.Container.In() {
			http.Error(w, "Panel account required", http.StatusForbidden)
			return
		}
		query, err := neturl.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "Invalid Panel URL", http.StatusBadRequest)
			return
		}
		if values, ok := query["t"]; ok {
			if !desktopPanelDocumentRequest(r) || r.URL.Path != a.path || len(query) != 1 || len(values) != 1 ||
				r.Header.Get("Sec-Purpose") != "" || r.Header.Get("Purpose") != "" || !a.redeem(values[0]) {
				http.Error(w, "Open the Panel again from the desktop", http.StatusForbidden)
				return
			}
			serveDesktopPanelBootstrap(w, &desktopPanelStart{Session: a.session, Landing: a.landing})
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/static/") {
			servePanelStatic(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/record-codecs/") {
			servePanelRecordCodecs(w, r)
			return
		}
		credentials := r.Header.Values("Authorization")
		if len(credentials) == 0 && desktopPanelDocumentRequest(r) && query.Get("k") == desktopPanelRouteKey {
			serveDesktopPanelBootstrap(w, nil)
			return
		}
		if len(credentials) != 1 || !a.opened() || subtle.ConstantTimeCompare([]byte(credentials[0]), []byte("Bearer "+a.session)) != 1 {
			http.Error(w, "Open the Panel from the desktop", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(r.Header.Get("Origin") != origin || r.Header.Get("X-Panel-Key") != desktopPanelRouteKey) {
			http.Error(w, "Panel action requires its own page", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), desktopPanelWindowKey{}, true)))
	})
}
