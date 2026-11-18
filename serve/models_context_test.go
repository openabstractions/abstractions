package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type fakeTypedContext struct {
	values map[string]string
	err    error
}

func (f fakeTypedContext) ReadTypedContext(context.Context, []string) (configwire.ReadResult, error) {
	if f.err != nil {
		return configwire.ReadResult{}, f.err
	}
	return configwire.ReadResult{Outcome: configwire.ReadOutcomeRead, Entries: []configwire.Entry{
		{Key: modelContextKey, Value: &configwire.Value{Kind: configwire.ValueKindTextMap, TextMap: f.values}}}}, nil
}

// The inventory reports the context one conversation gets: the model host's
// whole engine context divided by its slots. Qwen3.6 35B on a machine whose
// memory is unknown runs its trained 262144 tokens in one slot (ruling BB).
func TestHostedContextsReportOneConversation(t *testing.T) {
	entries := codeCatalogue(context.Background(), nil)
	if len(entries) == 0 {
		t.Fatal("no curated code entry")
	}
	entry := entries[0]
	pin := entry.Digest + ":" + strconv.FormatInt(entry.DownloadBytes, 10)
	models := []hostedModel{{Name: "qwen3.6-35b-a3b", Store: "hf", Object: "weights", Content: pin}, {Name: "unpinned", Store: "hf", Object: "other"}}
	for _, tc := range []struct {
		name   string
		pool   int64
		choice fakeTypedContext
		want   int64
	}{
		{"unknown-memory", 0, fakeTypedContext{}, 262144},
		{"large-machine-automatic", 128 << 30, fakeTypedContext{}, 262144},
		{"large-machine-chosen", 128 << 30, fakeTypedContext{values: map[string]string{entry.Family: "65536"}}, 65536},
		{"choice-unreadable", 128 << 30, fakeTypedContext{err: errors.New("no service")}, 262144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choice := modelContextChoice(func() (typedContextReader, error) { return tc.choice, nil })
			read := hostedContexts(models, entries, chatCatalogue(context.Background(), nil), planConversationContext(func(ctx context.Context) modelservice.Catalogue { return chatCatalogue(ctx, nil) }, func() int64 { return tc.pool }, choice))
			got := read(context.Background(), []string{"qwen3.6-35b-a3b", "unpinned"})
			if got["qwen3.6-35b-a3b"] != tc.want || len(got) != 1 {
				t.Fatalf("contexts %v, want qwen at %d only", got, tc.want)
			}
		})
	}
}

// The model host is OA's own provider: its registration names model_context,
// the runtime accepts that catalogue key, and the Keep its launch runs writes
// the exact read rule, so the quiet key-read decision permits it and no person
// question is ever needed. Before Keep the quiet decision refuses.
func TestModelHostContextReadIsQuietForItsOwnRegistration(t *testing.T) {
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	if err := r.policy.RegisterAction(host.ConfigKeyReadAction); err != nil {
		t.Fatal(err)
	}
	known := func(key string) bool {
		for _, d := range configwire.ConfigKeyDescriptors() {
			if d.Key == key {
				return true
			}
		}
		return false
	}
	spec := registration.RegistrationSpec{Providers: []registration.ProviderFacet{{Name: modelHostName, ConfigKeys: []string{modelContextKey}}}}
	keys, err := providerConfigKeys(spec, known)
	if err != nil || len(keys) != 1 || keys[0] != modelContextKey {
		t.Fatalf("keys %v, %v", keys, err)
	}
	program := filepath.Join(t.TempDir(), modelHostProgram+".exe")
	subject := rwire.Subject{Account: r.owner, Program: program}
	if d := r.decide(ctx, subject, host.ConfigKeyReadAction, modelContextKey); d.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("read permitted before Keep")
	}
	if err := r.keepProviderConfig(ctx, program, keys); err != nil {
		t.Fatal(err)
	}
	if d := r.decide(ctx, subject, host.ConfigKeyReadAction, modelContextKey); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("model host read %s after Keep", d.Outcome)
	}
	var _ host.QuietDecider = r
}

// A pinned variant the coding ranking leaves out reports the person's chosen
// size before its load, as the model host plans it at the load.
func TestAPinnedVariantReportsTheChosenContextBeforeItsLoad(t *testing.T) {
	file := func(name, hex string) []modelservice.OfferFile {
		return []modelservice.OfferFile{{Name: name, Digest: "sha256:" + strings.Repeat(hex, 64), Size: 1 << 30}}
	}
	catalogue := modelservice.NewCatalogue("chat-test", "1.0.0", []modelservice.Offer{
		{Model: "base", Chat: true, MaxContext: 262144, Files: file("Base-35B-Q8_0.gguf", "a")},
		{Model: "variant", Chat: true, MaxContext: 262144, BaseModel: "base", Files: file("Base-35B-Q4_K_M.gguf", "b")},
	})
	variant, ok := catalogue.Entry("sha256:"+strings.Repeat("b", 64), 1<<30)
	if !ok {
		t.Fatal("the variant has no catalogue entry")
	}
	models := []hostedModel{{Name: "variant", Store: "hf", Object: "weights", Content: variant.Digest + ":" + strconv.FormatInt(variant.DownloadBytes, 10)}}
	choice := modelContextChoice(func() (typedContextReader, error) {
		return fakeTypedContext{values: map[string]string{variant.Family: "65536"}}, nil
	})
	contexts := planConversationContext(func(context.Context) modelservice.Catalogue { return catalogue }, func() int64 { return 0 }, choice)
	got := hostedContexts(models, nil, catalogue, contexts)(t.Context(), []string{"variant"})
	if got["variant"] != 65536 {
		t.Fatalf("contexts %v, want the variant at the chosen 65536", got)
	}
}
