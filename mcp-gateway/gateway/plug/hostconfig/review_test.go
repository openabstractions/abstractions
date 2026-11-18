package hostconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An undo record of an earlier release, whose editor put permissions first,
// gives back the person's bytes: the first member goes from its start
// through the comma after it.
func TestUndoOfAFirstMemberKeepsThePersonsLayout(t *testing.T) {
	person := "{\n  \"model\": \"opus\"\n}\n"
	written := "{\"permissions\":{\"allow\":[\"a\"]},\n  \"model\": \"opus\"\n}\n"
	doc, err := JSON([]byte(written))
	if err != nil {
		t.Fatal(err)
	}
	next, removeFile, err := RemoveEntries(doc, allow, []string{"a"}, Undo{Added: []string{"a"}, Made: "permissions"})
	if err != nil || removeFile || string(next) != person {
		t.Fatalf("got %q %v %v, want %q", next, removeFile, err, person)
	}
	list := "{\"l\": [\"a\",\n  \"b\"]}"
	doc, _ = JSON([]byte(list))
	if next, _ := doc.WithoutEntry([]string{"l"}, "a"); string(next) != "{\"l\": [\"b\"]}" {
		t.Fatalf("first entry: %q", next)
	}
}

// An existing empty file is the person's: undo leaves a file there.
func TestAnEmptyFileIsNotMadeByTheIntegration(t *testing.T) {
	doc, _ := JSON([]byte{})
	_, pending, _, err := AddEntries(doc, allow, []string{"a"}, Undo{}, nil)
	if err != nil || pending.Made == "file" {
		t.Fatalf("an empty file reads as made by the integration: %+v %v", pending, err)
	}
	doc, _ = JSON(nil)
	if _, pending, _, _ := AddEntries(doc, allow, []string{"a"}, Undo{}, nil); pending.Made != "file" {
		t.Fatalf("a missing file: %+v", pending)
	}
}

// A TOML value with a comment that repeats it changes at the value only.
func TestTOMLWithChangesTheValueAndNotItsComment(t *testing.T) {
	doc, err := TOML([]byte("[s]\nx = 60 # was 60\n"))
	if err != nil {
		t.Fatal(err)
	}
	if next, err := doc.With([]string{"s", "x"}, 90); err != nil || string(next) != "[s]\nx = 90 # was 60\n" {
		t.Fatalf("got %q %v", next, err)
	}
}

// A repeated member is refused: the host reads the last one, the reader
// would edit the first.
func TestARepeatedMemberIsRefused(t *testing.T) {
	doc, _ := JSON([]byte(`{"permissions":{"allow":["x"]},"permissions":{"allow":[]}}`))
	if _, err := doc.WithEntry(allow, "a"); !errors.Is(err, ErrShape) {
		t.Fatalf("JSON: %v", err)
	}
	toml, _ := TOML([]byte("[s]\nx = 1\nx = 2\n"))
	if _, err := toml.With([]string{"s", "x"}, 3); !errors.Is(err, ErrShape) {
		t.Fatalf("TOML: %v", err)
	}
}

// A change that writes nothing creates no folder, and a staged copy a
// crashed write left goes at the next write.
func TestChangeCreatesNothingWithoutAWrite(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), ".codex", "config.toml")
	_ = Change(ctx, missing, t.TempDir(), func(current []byte) ([]byte, error) {
		_, err := TOML(current)
		if err == nil {
			err = Unchanged
		}
		return nil, err
	})
	if _, err := os.Stat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder was made: %v", err)
	}
	side := t.TempDir()
	path := write(t, "settings.json", "{}")
	stale := filepath.Join(side, "settings.json.1.tmp")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Change(ctx, path, side, func([]byte) ([]byte, error) { return []byte(`{"a":1}`), nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staged copy stays: %v", err)
	}
}
