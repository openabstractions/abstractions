//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
)

// writeTemplateModel writes a model file the template's engine reads: a
// .safetensors file with no tensors whose header metadata holds text.
func writeTemplateModel(t *testing.T, path, text string) {
	t.Helper()
	header, err := json.Marshal(map[string]map[string]string{"__metadata__": {"text": text}})
	if err != nil {
		t.Fatal(err)
	}
	header = append(header, bytes.Repeat([]byte(" "), (8-len(header)%8)%8)...)
	data := binary.LittleEndian.AppendUint64(nil, uint64(len(header)))
	if err := os.WriteFile(path, append(data, header...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestServePackageServesTwoHostedModels installs the engine template's
// package root, whose provider runs on serve-package, and hosts two model
// files of a store with "models host" while the provider runs. Each
// recipe's object carries the role "model", which the package's one
// required part, weights, takes. A chat turn for each model answers that
// model's own line, from the file its launch received as {part:weights};
// the model an offer of the package names gets the offer's first value of
// mood as {option:mood}. The launch words' own model still answers.
func TestServePackageServesTwoHostedModels(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	root := filepath.Join(tools, enginePackagesDir, "engine-template")
	packTemplateRoot(t, vcvars, root)
	// The package offers model-b with the setting mood, loud first.
	offers := `{"offers":[{"model":"model-b","title":"Model B","engine":"engine-template","modalities":["chat"],"license":"MIT",` +
		`"files":[{"role":"weights","name":"b.safetensors","artifact":{"digest":"sha256:` + strings.Repeat("0", 64) + `","size":1},` +
		`"sources":[{"scheme":"https","locator":"https://example.invalid/b.safetensors"}],"path":"b.safetensors"}],` +
		`"options":[{"name":"mood","values":["loud","plain"]}]}]}`
	if err := os.WriteFile(filepath.Join(root, "models.json"), []byte(offers), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSums(t, root)
	program := filepath.Join(root, "engine-template-provider.exe")
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, program) }
	imageIsOurs(t, true)

	store := filepath.Join(t.TempDir(), "models")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTemplateModel(t, filepath.Join(store, "a.safetensors"), "Alpha answers here.")
	writeTemplateModel(t, filepath.Join(store, "b.safetensors"), "Beta answers here.")
	config := filepath.Join(t.TempDir(), "stores.json")
	encoded, err := json.Marshal(map[string]any{"extra_roots": []map[string]string{{"store": "template-store", "path": store}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INVENTORYD_CONFIG", config)

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, program, "engine-template")
	self := testProgram(t)
	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "engine-template", true)

	chat, err := client.New(options.endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	type turn struct {
		reply inferenceclient.Reply
		err   error
	}
	ask := func(model string) inferenceclient.Reply {
		got := startPastActivation(t, func() turn {
			reply, err := chat1Complete(t.Context(), chat, inferenceclient.Request{Model: model, Options: &inferenceclient.Options{MaxOutput: 16},
				Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Say hi."}}}}})
			return turn{reply, err}
		}, func(r turn) bool {
			return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
		})
		if got.err != nil {
			t.Fatalf("complete %s: %v", model, got.err)
		}
		t.Logf("%s answered %s %q, text %q", model, got.reply.Outcome, got.reply.Reason, replyText(got.reply))
		return got.reply
	}
	// The provider runs before the models are hosted.
	if reply := ask("engine-template"); replyText(reply) != "Hello from the engine template." {
		t.Fatalf("the launch words' model answered %s %q, text %q", reply.Outcome, reply.Reason, replyText(reply))
	}
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "60s", "--engine-id", "engine-template"}
	for _, m := range []struct{ name, object string }{{"model-a", "a.safetensors"}, {"model-b", "b.safetensors"}} {
		var output, diagnostics bytes.Buffer
		if err := modelsHostCommand("models host", append(append([]string{"--as", m.name}, endpoint...), "template-store/"+m.object), &output, &diagnostics); err != nil {
			t.Fatalf("models host %s: %v\n%s%s", m.name, err, output.String(), diagnostics.String())
		}
	}
	for model, want := range map[string]string{"model-a": "Alpha answers here.", "model-b": "BETA ANSWERS HERE.", "engine-template": "Hello from the engine template."} {
		if reply := ask(model); reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != want {
			t.Errorf("%s answered %s %q, text %q, want %q", model, reply.Outcome, reply.Reason, replyText(reply), want)
		}
	}
}
