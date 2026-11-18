// Command notes-app is a small notes application that publishes its notes and
// three commands through OpenAbstractions' App Model: read a note, add a note
// and delete a note.
//
// Run with no arguments, it registers itself with the runtime. The runtime
// starts it again with --owned-host when someone reads the application, and
// it serves its notes over that connection.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/appmodelhost"
)

const (
	name    = "notes-app"
	version = "0.9.1"
	library = "abstraction_facade_appmodel.dll"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--owned-host" {
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: notes-app")
		os.Exit(2)
	}
	if err := register(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// register asks the runtime to register this program under its manifest's
// name. The first time, the runtime asks the person; run it again after the
// answer.
func register(out io.Writer) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	binding, err := facade.Discover().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Register(applications.RegisterRequest{Program: program})
	if err != nil {
		return err
	}
	switch {
	case change.Outcome == applications.OutcomeApplied:
		fmt.Fprintln(out, "registered: notes-app")
	case change.Reason == "name_pending":
		fmt.Fprintln(out, "OpenAbstractions asks you to allow notes-app. Answer, then run notes-app again.")
	default:
		return fmt.Errorf("register: %s %s", change.Outcome, change.Reason)
	}
	return nil
}

// libraryPath is the App Model library beside this program.
func libraryPath() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(program), library)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("copy %s from the OpenAbstractions tools folder beside notes-app", library)
	}
	return path, nil
}

func serve() error {
	path, err := libraryPath()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return appmodelhost.ServeOwned(ctx, facade.Discover(), path, name, version, newNotes().declare, os.Stdin, os.Stdout)
}

// notes is the application's state: numbered notes in memory.
type notes struct {
	mu   sync.Mutex
	next int
	text map[string]string
}

func newNotes() *notes {
	return &notes{next: 2, text: map[string]string{"1": "Welcome to notes-app."}}
}

func (n *notes) read() ([]appmodel.Entity, []appmodel.Collection) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ids := make([]string, 0, len(n.text))
	for id := range n.text {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { a, _ := strconv.Atoi(ids[i]); b, _ := strconv.Atoi(ids[j]); return a < b })
	entities := make([]appmodel.Entity, 0, len(ids))
	for _, id := range ids {
		properties, _ := json.Marshal(map[string]string{"text": n.text[id]})
		entities = append(entities, appmodel.Entity{ID: id, Kind: "note", Label: "Note " + id, Properties: string(properties)})
	}
	return entities, []appmodel.Collection{{Kind: "note", IDs: ids}}
}

const (
	noteSchema = `{"type":"object","properties":{"text":{"type":"string"}}}`
	idSchema   = `{"type":"object","required":["id"],"additionalProperties":false,"properties":{"id":{"type":"string"}}}`
	textSchema = `{"type":"object","required":["text"],"additionalProperties":false,"properties":{"text":{"type":"string","maxLength":4096}}}`
	noteResult = `{"type":"object","properties":{"id":{"type":"string"},"text":{"type":"string"}}}`
)

// declare declares the note kind, the three commands and the one context.
func (n *notes) declare(r *appmodelhost.Registry) error {
	if err := r.Kind(appmodel.Kind{Name: "note", Title: "Note", Schema: noteSchema, Fields: []appmodel.KindField{}}); err != nil {
		return err
	}
	commands := []struct {
		spec   appmodel.CommandSpec
		handle func(*appmodelhost.Call) (json.RawMessage, error)
	}{
		{appmodel.CommandSpec{Name: "note.read", Title: "Read a note", Class: appmodel.CommandClassRead, InputSchema: idSchema, OutputSchema: noteResult, Targets: []string{}}, n.readNote},
		{appmodel.CommandSpec{Name: "note.add", Title: "Add a note", Class: appmodel.CommandClassEdit, InputSchema: textSchema, OutputSchema: noteResult, Targets: []string{}}, n.addNote},
		{appmodel.CommandSpec{Name: "note.delete", Title: "Delete a note", Class: appmodel.CommandClassDestroy, InputSchema: idSchema, OutputSchema: noteResult, Targets: []string{}}, n.deleteNote},
	}
	for _, c := range commands {
		if err := r.Command(c.spec, c.handle); err != nil {
			return err
		}
	}
	_, err := r.Context("notes", "Notes", n.read)
	return err
}

func arguments(call *appmodelhost.Call, into any) error {
	if err := json.Unmarshal([]byte(call.Invocation.Arguments), into); err != nil {
		return appmodelhost.Refuse("invalid", "arguments")
	}
	return nil
}

func result(id, text string) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"id": id, "text": text})
}

func (n *notes) readNote(call *appmodelhost.Call) (json.RawMessage, error) {
	var a struct{ ID string }
	if err := arguments(call, &a); err != nil {
		return nil, err
	}
	n.mu.Lock()
	text, ok := n.text[a.ID]
	n.mu.Unlock()
	if !ok {
		return nil, appmodelhost.Refuse("not_found", "entity")
	}
	return result(a.ID, text)
}

func (n *notes) addNote(call *appmodelhost.Call) (json.RawMessage, error) {
	var a struct{ Text string }
	if err := arguments(call, &a); err != nil {
		return nil, err
	}
	n.mu.Lock()
	id := strconv.Itoa(n.next)
	n.next++
	n.text[id] = a.Text
	n.mu.Unlock()
	return n.commit(call, id, a.Text)
}

func (n *notes) deleteNote(call *appmodelhost.Call) (json.RawMessage, error) {
	var a struct{ ID string }
	if err := arguments(call, &a); err != nil {
		return nil, err
	}
	n.mu.Lock()
	text, ok := n.text[a.ID]
	delete(n.text, a.ID)
	n.mu.Unlock()
	if !ok {
		return nil, appmodelhost.Refuse("not_found", "entity")
	}
	return n.commit(call, a.ID, text)
}

// commit records the change as the call's step, which gives the notes a new
// revision.
func (n *notes) commit(call *appmodelhost.Call, id, text string) (json.RawMessage, error) {
	if call.Context == nil {
		return nil, errors.New("a change needs the notes context")
	}
	if _, err := call.Context.Commit(); err != nil {
		return nil, err
	}
	return result(id, text)
}
