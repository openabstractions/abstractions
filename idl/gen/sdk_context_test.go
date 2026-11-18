package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Go client row's context form matches the hand type its constructor
// returns: an unknown form, a form on another kind of row, a missing form on a
// type whose calls take a context, and a form the type does not have are
// refused (rulings 2026-11-24 generated-only-3, 2).
func TestSDKContextForms(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "openabstractions-flat", "abstraction-x", "go", "client")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	src := `package client

import "context"

type First struct{}
type Suffix struct{}
type Both struct{}
type Plain struct{}

func NewFirst() *First   { return nil }
func NewSuffix() *Suffix { return nil }
func NewBoth() *Both     { return nil }
func NewPlain() *Plain   { return nil }

func (c *First) Read(ctx context.Context, id string) error      { return nil }
func (c *First) WithContext(ctx context.Context) *First         { return c }
func (c *Suffix) Read(id string) error                          { return nil }
func (c *Suffix) ReadContext(ctx context.Context, id string) error { return nil }
func (c *Both) Observe(ctx context.Context) error               { return nil }
func (c *Both) Read(id string) error                            { return nil }
func (c *Both) ReadContext(ctx context.Context, id string) error   { return nil }
func (c *Plain) Read(id string) error                           { return nil }
`
	if err := os.WriteFile(filepath.Join(pkg, "client.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "idl"), 0o755); err != nil {
		t.Fatal(err)
	}
	row := func(ctor, form string) string {
		r := "abstraction.x/a@1\tgo\tclient\tgithub.com/openabstractions/abstraction-x/go/client." + ctor
		if form != "-" {
			r += "\t" + form
		}
		return r + "\n"
	}
	cases := []struct {
		row, refusal string
	}{
		{row("NewFirst", "first"), ""},
		{row("NewSuffix", "suffix"), ""},
		{row("NewBoth", "first,suffix"), ""},
		{row("NewPlain", "-"), ""},
		{row("NewFirst", "-"), `context form "first"`},
		{row("NewSuffix", "first"), `context form "suffix"`},
		{row("NewBoth", "suffix"), `context form "first,suffix"`},
		{row("NewPlain", "first"), "take no context"},
		{row("NewFirst", "ctx"), "unknown context form"},
		{row("NewGone", "first"), "declares no function NewGone"},
		{"abstraction.x/a@1\tpython\tclient\tm:C|C(binding)\tfirst\n", "only a Go client row"},
		{"abstraction.x/a@1\tgo\tname\tX\tsuffix\n", "only a Go client row"},
	}
	p := filepath.Join(root, "idl", "names.tsv")
	for _, c := range cases {
		if err := os.WriteFile(p, []byte(c.row), 0o644); err != nil {
			t.Fatal(err)
		}
		clientPackages.Delete(pkg)
		_, err := readSDKNames(p)
		switch {
		case c.refusal == "" && err != nil:
			t.Errorf("row %q refused: %v", c.row, err)
		case c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)):
			t.Errorf("row %q: want a refusal naming %q, got %v", c.row, c.refusal, err)
		}
	}
	// The committed table's Go client rows each declare their type's form.
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	names, err := readSDKNames(filepath.Join(repo, "idl", "sdk_names.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range names.rows {
		if r.Lang == "go" && r.Kind == "client" && !strings.HasPrefix(r.Value, "github.com/openabstractions/") {
			t.Errorf("line %d: %q names no import path", r.Line, r.Value)
		}
	}
}
