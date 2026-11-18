//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/typedpermission"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A package no catalogue lists offers two models, one of them behind an
// https origin that answers 401 without the person's credential, and a
// third whose source names a credential. The person's saved credential is
// scoped to that host. The person's Download of each offer is accepted,
// both jobs succeed, only the gated file's request carries the credential,
// and the package's facet serves both downloaded models. The offer naming a
// credential has no Download row.
func TestStrangerVideoOfferDownloadsGatedFile(t *testing.T) {
	b := newOfferBed(t)
	const secret = "OFFER_FIXTURE_DUMMY_7c21"
	const gatedText, openText = "Gated answers here.", "Open answers here."
	files := map[string][]byte{"gated.safetensors": templateModelBytes(t, gatedText), "open.safetensors": templateModelBytes(t, openText)}
	var mu sync.Mutex
	carried := map[string][]string{}
	origin := newTrustedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		carried[name] = append(carried[name], r.Header.Get("Authorization"))
		mu.Unlock()
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name == "gated.safetensors" && r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "credential required", http.StatusUnauthorized)
			return
		}
		http.ServeContent(w, r, name, time.Unix(1, 0), bytes.NewReader(body))
	}))
	_, port, err := net.SplitHostPort(strings.TrimPrefix(origin.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	savedPort := credentialSchemePort
	credentialSchemePort = port
	t.Cleanup(func() { credentialSchemePort = savedPort })
	offer := func(model, name, credential string) map[string]any {
		source := map[string]string{"scheme": "https", "locator": origin.URL + "/" + name}
		if credential != "" {
			source["credential"] = credential
		}
		body := files[name]
		return map[string]any{"model": model, "title": model, "engine": b.engine, "modalities": []string{"chat"}, "license": "MIT",
			"files": []map[string]any{{"role": "weights", "name": name, "path": name,
				"artifact": map[string]any{"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(body)), "size": len(body)},
				"sources":  []map[string]string{source}}}}
	}
	encoded, err := json.Marshal(map[string]any{"offers": []map[string]any{
		offer("model-gated", "gated.safetensors", ""), offer("model-open", "open.safetensors", ""), offer("model-named", "open.safetensors", "hub")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.root, "models.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSums(t, b.root)
	b.start()

	out, diagnostics, err := runCredentialsWithRuntimeProof(t, secret+"\n", "add", "hub", "--target", "127.0.0.1",
		"--for", "abstraction.download/http-execution@1", "--from-stdin", "--endpoint", b.options.endpoint, "--timeout", testWaitFlag(t))
	requireUserScopeAdd(t, err, out+diagnostics)
	if strings.Contains(out+diagnostics, secret) {
		t.Fatal("credentials add wrote the secret")
	}

	eventuallyInTest(t, "the Download row of model-gated", func() bool { return b.downloadRow("model-gated") })
	if answer := b.panelCall("download", "model-gated"); !strings.Contains(answer, "credential:not_permitted:hub") {
		t.Fatalf("the first Download of the gated file: %s", answer)
	}
	// The question is raised beside the refusal; the person answers it once
	// it shows.
	answer := ""
	eventuallyInTest(t, "the person's Allow of the credential question", func() bool {
		answer = b.panelCall("allow", "hub")
		return answer == "allowed" || !strings.HasPrefix(answer, "no question")
	})
	if answer != "allowed" {
		t.Fatalf("the person's Allow of the credential question: %s", answer)
	}
	b.download("model-gated")
	b.download("model-open")
	answers := map[string]string{"model-gated": gatedText, "model-open": openText}
	// Each arrival changes the facet's hosted models; the questions go once
	// both are listed.
	for model := range answers {
		eventuallyInTest(t, model+" in the model list", func() bool { _, ok := b.listed("chat", model); return ok })
	}
	for model, text := range answers {
		if reply := b.ask(model, "Say hi."); replyText(reply) != text {
			t.Fatalf("%s answered %s %q, text %q, want %q", model, reply.Outcome, reply.Reason, replyText(reply), text)
		}
	}
	if b.downloadRow("model-named") {
		t.Fatal("an offer whose source names a credential has a Download row")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, auth := range carried["open.safetensors"] {
		if auth != "" {
			t.Fatal("the open file's request carried a credential")
		}
	}
	gated := carried["gated.safetensors"]
	if len(gated) < 2 || gated[0] != "" || gated[len(gated)-1] != "Bearer "+secret {
		t.Fatalf("the gated file was asked first without, then with the credential; it was asked %d times", len(gated))
	}
}

// offerPanelAllow answers the pending permission question about using the
// credential name with Allow, as the person does in the Panel: the Book
// records the answer and the answer writes the rule.
func offerPanelAllow(t *testing.T, endpoint string, expect listen.ServerExpectation, name string) string {
	machine := client.NewVerified(endpoint, expect)
	permission, err := machine.ResolveAsksPermissionOperator(t.Context(), local)
	if err != nil {
		return "asks: " + err.Error()
	}
	policy, err := machine.ResolveRightsOperatorV2(t.Context(), local)
	if err != nil {
		return "rights: " + err.Error()
	}
	page, err := permission.ListPermissionsContext(t.Context(), "", 64)
	if err != nil || page.Outcome.String() != "page" {
		return fmt.Sprintf("questions: %+v %v", page, err)
	}
	var seen []string
	for _, r := range page.Records {
		if r.Key != asks.TypedPermissionKey || r.Option != "" {
			continue
		}
		details, err := typedpermission.ReadPermissionDetailsContext(t.Context(), permission, probeSelf().Account, r.ID, typedPermissionValidators())
		if err != nil || details.Effect == nil || len(details.Effect.Selections) != 1 {
			seen = append(seen, fmt.Sprintf("details %v", err))
			continue
		}
		selection := details.Effect.Selections[0]
		target, err := credentials.DecodeCredentialTarget(selection.Selector.Target)
		seen = append(seen, selection.Permission.Action+" "+target.Name)
		if err != nil || selection.Permission.Action != credentials.ActionApply || target.Name != name {
			continue
		}
		answered, err := grants.AnswerPermissionQuestion(t.Context(), permission, policy, details.Effect.Subject.Account, r.ID, "allow")
		if err != nil || answered.Edit == nil || answered.Edit.Outcome.String() != "applied" {
			return fmt.Sprintf("answer %+v %v", answered, err)
		}
		return "allowed"
	}
	return "no question about " + name + " in " + strings.Join(seen, "; ")
}
