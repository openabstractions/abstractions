package main

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// connectionPageMovedSentence answers a call an older connection page,
// still open, makes to a route that no longer exists.
const connectionPageMovedSentence = "This page has moved. Open the app again from Apps."

// connectionPagesMoved serves /connections/<entry> for every catalogue entry
// that has no connection page of its own: the page itself leads to the
// shared app page of the entry's integration, and each of its former calls
// answers 410 with one plain sentence. Entries with their own page register
// longer patterns, which the mux prefers.
func connectionPagesMoved(mux *http.ServeMux, key string) {
	mux.HandleFunc("/connections/", func(w http.ResponseWriter, r *http.Request) {
		entry, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/connections/"), "/")
		helper := integrations.HelperOf(entry)
		if helper == "" {
			http.NotFound(w, r)
			return
		}
		if rest != "" {
			guard(key, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, connectionPageMovedSentence, http.StatusGone)
			})(w, r)
			return
		}
		panelDocumentGuard(key, func(w http.ResponseWriter, r *http.Request) {
			target := appPagePrefix + url.PathEscape(helper)
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
		})(w, r)
	})
}
