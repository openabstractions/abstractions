package main

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

// TestDownloadDropsTheKeyOnARedirectToAnotherHost saves a key for one site
// through the started runtime and downloads from that site, which answers
// with a redirect to the same server under another host name. The first
// request carries the key; the redirected one carries none, and the
// download ends without the gated bytes.
func TestDownloadDropsTheKeyOnARedirectToAnotherHost(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := credentialsRuntime(t)
	endpoint := options.endpoint
	exe := testProgram(t)
	var (
		mu   sync.Mutex
		seen []string
	)
	var other string
	origin := newTrustedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path == "/hop.bin" {
			http.Redirect(w, r, other+"/gated.bin", http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testCredentialSecret {
			http.Error(w, "credential required", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("gated bytes"))
	}))
	u, err := url.Parse(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	other = "https://[::1]:" + u.Port()

	out, diag, err := runCredentialsWithRuntimeProof(t, testCredentialSecret+"\n", "add", "site", "--target", "127.0.0.1", "--for", "abstraction.download/http-execution@1", "--from-stdin", "--use-by", exe, "--endpoint", endpoint, "--timeout", "30s")
	requireUserScopeAdd(t, err, out+diag)

	sink := t.TempDir()
	var stdout, stderr bytes.Buffer
	exit := downloadCommand(withRuntimeProgram(t, []string{origin.URL + "/hop.bin", "--credential", "site", "--endpoint", endpoint, "--out", sink, "--json", "--timeout", "30s"}), &stdout, &stderr)
	if exit == nil {
		t.Fatalf("the redirected download completed\n%s", stdout.String())
	}
	if data, err := os.ReadFile(sink + "/hop.bin"); err == nil && strings.Contains(string(data), "gated") {
		t.Fatal("the other host's gated bytes arrived")
	}
	mu.Lock()
	defer mu.Unlock()
	keyed, redirected := 0, 0
	for _, line := range seen {
		host, auth, _ := strings.Cut(line, " ")
		if strings.HasPrefix(host, "127.0.0.1:") && auth == "Bearer "+testCredentialSecret {
			keyed++
		}
		if strings.HasPrefix(host, "[::1]:") {
			redirected++
			if auth != "" {
				t.Fatalf("the redirected request to %s carried %q", host, auth)
			}
		}
	}
	if keyed == 0 || redirected == 0 {
		t.Fatalf("requests seen: %v (exit %v)\n%s", seen, exit, stderr.String())
	}
}
