package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// Ruling 2026-11-24 item 49.4: a live kept application that declares the App
// Model kind model_folders and publishes a folder as one of its entities
// makes the path-reader check count a file in that folder as read, through
// the gateway's own owned channel, registry and schema. A file outside it
// stays unread; an application that does not declare the kind is not read;
// a read that fails counts every file as read. The application is a fixture
// app, not ComfyUI: the reader names no application.
func TestPathReadersReadModelFoldersAnApplicationPublishes(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	own := t.TempDir()
	published := filepath.Join(own, "published")
	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("weights"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inside := write(filepath.Join(published, "diffusion", "model.safetensors"))
	beside := write(filepath.Join(own, "jobs", "model.safetensors"))

	plain := f.description
	declaring := *plain
	declaring.Kinds = append(append([]appmodel.Kind(nil), plain.Kinds...), appmodel.Kind{Name: modelFoldersKind, Title: "Model folders",
		Schema: `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`, Fields: []appmodel.KindField{}})
	var reads atomic.Int32
	var fail atomic.Bool
	properties, _ := json.Marshal(map[string]string{"path": published})
	// A network folder is left out with one line; it is never opened.
	network, _ := json.Marshal(map[string]string{"path": `\\server\share\models`})
	f.mu.Lock()
	f.description = &declaring
	f.answer = func(tool string, arguments json.RawMessage) []byte {
		if tool != "app_read" {
			return nil
		}
		reads.Add(1)
		request, err := appmodel.DecodeReadRequest([]byte(arguments))
		if err != nil {
			t.Errorf("app_read arguments %s: %v", arguments, err)
			return nil
		}
		snapshot := appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomePage, Context: request.Context, Revision: "r1",
			Entities: []appmodel.Entity{
				{ID: "note-1", Kind: "note", Properties: `{}`},
				{ID: "folder-1", Kind: modelFoldersKind, Label: "Models", Properties: string(properties)},
				{ID: "folder-2", Kind: modelFoldersKind, Label: "Share", Properties: string(network)},
			}, Collections: []appmodel.Collection{}, Selections: []appmodel.Selection{}}
		if fail.Load() {
			snapshot = appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomeUnavailable, Context: request.Context, Revision: "r1",
				Entities: []appmodel.Entity{}, Collections: []appmodel.Collection{}, Selections: []appmodel.Selection{}, Reason: "busy"}
		}
		raw, _ := appmodel.ToJSON(&snapshot)
		return raw
	}
	f.mu.Unlock()
	describe := func() {
		// A description the application serves anew is read again.
		f.s.descriptionMu.Lock()
		f.s.description = nil
		f.s.descriptionMu.Unlock()
	}
	describe()

	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	var logs strings.Builder
	r := pathReaders{jobs: own, view: func() (pathReaderView, error) { return pathReaderView{}, nil },
		published: applicationModelFolders(ctx, f.g, t.Logf),
		logf:      func(format string, args ...any) { logs.WriteString(format + "\n") }}
	if !r.reads(inside) {
		t.Fatalf("a file in the folder the application publishes counted as unread; log:\n%s", logs.String())
	}
	if r.reads(beside) {
		t.Fatalf("a file outside the published folder counted as read; log:\n%s", logs.String())
	}
	if reads.Load() == 0 {
		t.Fatal("the application's model_folders were not read through app_read")
	}

	// A read that fails counts every file as read, with one line.
	fail.Store(true)
	if !r.reads(beside) {
		t.Fatalf("a file counted as unread while the application's read failed; log:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "the folders applications publish could not be read") {
		t.Fatalf("no line says why; log:\n%s", logs.String())
	}

	// An application whose description does not declare the kind is not
	// read, and its other entities name no folder.
	fail.Store(false)
	f.mu.Lock()
	f.description = plain
	f.mu.Unlock()
	describe()
	before := reads.Load()
	if r.reads(inside) {
		t.Fatalf("a folder of an application that declares no model_folders counted; log:\n%s", logs.String())
	}
	if reads.Load() != before {
		t.Fatal("an application that declares no model_folders was read")
	}
}
