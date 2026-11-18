package hostconfig

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A Claude settings file as a person keeps it: a byte order mark, CRLF line
// ends, comments, members the integration does not know, and no final
// newline.
const personJSON = "\uFEFF{\r\n  // my model\r\n  \"model\": \"opus\",\r\n  \"permissions\": {\r\n    \"allow\": [\r\n      \"Bash(git status)\", /* mine */\r\n      \"mcp__oa__oa_asks_watch\"\r\n    ],\r\n    \"deny\": [\"Read(.env)\"],\r\n  },\r\n  \"hooks\": {\"Stop\": []}\r\n}"

// A Codex config.toml as a person keeps it, with CRLF line ends.
const personTOML = "# Codex\r\nmodel = \"gpt-5\" # mine\r\n\r\n[mcp_servers.oa]\r\ncommand = 'C:\\oa\\plug.exe'\r\nargs = [\r\n  \"--x\", # one\r\n]\r\n\r\n[mcp_servers.other]\r\ncommand = \"x\"\r\n"

func write(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// An edit changes exactly its member: every other byte of a JSON file with
// comments, a byte order mark and CRLF, and of a TOML file, stays, and
// taking the member out again gives back the person's bytes.
func TestChangeKeepsEveryOtherByte(t *testing.T) {
	ctx := context.Background()
	side := t.TempDir()
	cases := []struct {
		name, file, text string
		member           []string
		value            any
		read             func([]byte) (Document, error)
		want             string
	}{
		{"json", "settings.json", personJSON, []string{"env", "OA"}, "1",
			func(b []byte) (Document, error) { return JSON(b) },
			strings.Replace(personJSON, `"hooks": {"Stop": []}`, `"hooks": {"Stop": []},"env":{"OA":"1"}`, 1)},
		{"toml", "config.toml", personTOML, []string{"mcp_servers", "oa", "tool_timeout_sec"}, 1800,
			func(b []byte) (Document, error) { return TOML(b) },
			strings.Replace(personTOML, "]\r\n\r\n[mcp_servers.other]", "]\r\ntool_timeout_sec = 1800\r\n\r\n[mcp_servers.other]", 1)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := write(t, c.file, c.text)
			edit := func(with bool) error {
				return Change(ctx, path, side, func(current []byte) ([]byte, error) {
					doc, err := c.read(current)
					if err != nil {
						return nil, err
					}
					if with {
						return doc.With(c.member, c.value)
					}
					return doc.Without(c.member)
				})
			}
			if err := edit(true); err != nil {
				t.Fatal(err)
			}
			if got := read(t, path); got != c.want {
				t.Fatalf("after With:\n%q\nwant\n%q", got, c.want)
			}
			if err := edit(false); err != nil {
				t.Fatal(err)
			}
			got := read(t, path)
			if c.name == "json" {
				// Without takes out the member that With added as a whole
				// object, leaving the container it created.
				doc, _ := JSON([]byte(got))
				next, _ := doc.Without([]string{"env"})
				got = string(next)
			}
			if got != c.text {
				t.Fatalf("after Without:\n%q\nwant the person's bytes\n%q", got, c.text)
			}
			if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
				t.Fatalf("the settings folder holds %d entries; the lock belongs in the side folder", len(entries))
			}
		})
	}
}

// A write between the read and the replace keeps the host's write: the edit
// runs again on the new bytes.
func TestChangeRunsEditAgainAfterHostWrite(t *testing.T) {
	path := write(t, "settings.json", "{\"a\": 1}\n")
	runs := 0
	err := Change(context.Background(), path, t.TempDir(), func(current []byte) ([]byte, error) {
		runs++
		if runs == 1 {
			// The host app saves the file while the edit runs.
			if err := os.WriteFile(path, []byte("{\"a\": 1, \"host\": true}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		doc, err := JSON(current)
		if err != nil {
			return nil, err
		}
		return doc.With([]string{"oa"}, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, path), "{\"a\": 1, \"host\": true,\"oa\":true}\n"; got != want || runs != 2 {
		t.Fatalf("got %q after %d runs, want %q after 2", got, runs, want)
	}
}

// A link, a file the reader does not recognise and a read-only file stay
// byte for byte, and the change reports why.
func TestChangeLeavesLinksAndUnknownShapes(t *testing.T) {
	ctx := context.Background()
	with := func(current []byte) ([]byte, error) {
		doc, err := JSON(current)
		if err != nil {
			return nil, err
		}
		return doc.With([]string{"oa"}, true)
	}
	for name, text := range map[string]string{
		"broken":  "{\"a\": 1,, // cut\n",
		"list":    "[1, 2]\n",
		"not utf": "{\"a\": \"\xff\"}",
	} {
		path := write(t, "settings.json", text)
		if err := Change(ctx, path, t.TempDir(), with); !errors.Is(err, ErrShape) {
			t.Fatalf("%s: got %v, want ErrShape", name, err)
		}
		if read(t, path) != text {
			t.Fatalf("%s: the file changed", name)
		}
	}
	toml := write(t, "config.toml", "[mcp_servers.oa\ncommand = 1\n")
	if err := Change(ctx, toml, "", func(current []byte) ([]byte, error) {
		doc, err := TOML(current)
		if err != nil {
			return nil, err
		}
		return doc.With([]string{"mcp_servers", "oa", "x"}, 1)
	}); !errors.Is(err, ErrShape) || read(t, toml) != "[mcp_servers.oa\ncommand = 1\n" {
		t.Fatalf("TOML: got %v", err)
	}

	readOnly := write(t, "settings.json", "{}\n")
	if err := os.Chmod(readOnly, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o600) })
	if err := Change(ctx, readOnly, t.TempDir(), with); err == nil || read(t, readOnly) != "{}\n" {
		t.Fatalf("read-only: got %v and %q", err, read(t, readOnly))
	}

	target := write(t, "real.json", "{}\n")
	link := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Logf("no link without Developer Mode: %v", err)
			return
		}
		t.Fatal(err)
	}
	if err := Change(ctx, link, t.TempDir(), with); !errors.Is(err, ErrShape) {
		t.Fatalf("link: got %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 || read(t, target) != "{}\n" {
		t.Fatalf("link: the link or its target changed (%v)", err)
	}
}

var allow = []string{"permissions", "allow"}

// addThenRemove adds want to the list at allow in the file at path and
// takes it out again, through Change and an undo record.
func addThenRemove(t *testing.T, path string, want []string, between func()) Undo {
	t.Helper()
	ctx := context.Background()
	record := filepath.Join(t.TempDir(), "undo.json")
	side := t.TempDir()
	var written Undo
	err := Change(ctx, path, side, func(current []byte) ([]byte, error) {
		saved, err := ReadUndo(ctx, record)
		if err != nil {
			return nil, err
		}
		doc, err := JSON(current)
		if err != nil {
			return nil, err
		}
		next, pending, after, err := AddEntries(doc, allow, want, saved, nil)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, Unchanged
		}
		if err := WriteUndo(ctx, record, pending); err != nil {
			return nil, err
		}
		written = after
		return next, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteUndo(ctx, record, written); err != nil {
		t.Fatal(err)
	}
	if between != nil {
		between()
	}
	saved, err := ReadUndo(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	err = Change(ctx, path, side, func(current []byte) ([]byte, error) {
		if current == nil {
			return nil, Unchanged
		}
		doc, err := JSON(current)
		if err != nil {
			return nil, err
		}
		next, removeFile, err := RemoveEntries(doc, allow, want, saved)
		switch {
		case err != nil:
			return nil, err
		case next == nil:
			return nil, Unchanged
		case removeFile:
			return next, Remove
		}
		return next, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return saved.Settled(nil)
}

// Undo gives back the person's bytes when nothing else changed; an entry the
// person had before stays; a container the integration made goes once
// empty; a file it made goes; and after the person's own change only the
// integration's entries go.
func TestUndoRemovesOnlyWhatItAdded(t *testing.T) {
	rules := []string{"mcp__oa__oa_messages_watch", "mcp__oa__oa_asks_watch"}
	for name, text := range map[string]string{
		"with list":      personJSON,
		"no permissions": "{\n  // mine\n  \"model\": \"opus\"\n}\n",
		"no allow":       "{\"permissions\": {\"deny\": []}}",
		"empty list":     "{\"permissions\": {\"allow\": [ ]}}\r\n",
	} {
		path := write(t, "settings.json", text)
		addThenRemove(t, path, rules, nil)
		if got := read(t, path); got != text {
			t.Fatalf("%s: undo left\n%q\nwant the person's bytes\n%q", name, got, text)
		}
	}
	// The person's earlier entry stays after the removal.
	path := write(t, "settings.json", personJSON)
	addThenRemove(t, path, rules, nil)
	if !strings.Contains(read(t, path), "mcp__oa__oa_asks_watch") {
		t.Fatal("the person's own entry went")
	}
	// A file the integration made goes again.
	missing := filepath.Join(t.TempDir(), "settings.json")
	addThenRemove(t, missing, rules, nil)
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file the integration made stays: %v", err)
	}
	// The person changes the file between: their change stays, ours go.
	path = write(t, "settings.json", "{\"model\": \"opus\"}\n")
	addThenRemove(t, path, rules, func() {
		raw := bytes.Replace([]byte(read(t, path)), []byte(`"opus"`), []byte(`"sonnet"`), 1)
		raw = bytes.Replace(raw, []byte(`"mcp__oa__oa_asks_watch"`), []byte(`"mcp__oa__oa_asks_watch","Bash(ls)"`), 1)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if got, want := read(t, path), "{\"model\": \"sonnet\",\"permissions\":{\"allow\":[\"Bash(ls)\"]}}\n"; got != want {
		t.Fatalf("after the person's change: %q, want %q", got, want)
	}
}

// A file another program holds open while the integration removes the file
// it made is written without the integration's entries in its place.
func TestRemoveWritesInPlaceWhenTheFileIsHeld(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "settings.json")
	var held *os.File
	beforeRemove = func(path string) {
		if runtime.GOOS == "windows" {
			held, _ = os.Open(path)
		}
	}
	t.Cleanup(func() {
		beforeRemove = func(string) {}
		if held != nil {
			held.Close()
		}
	})
	addThenRemove(t, missing, []string{"x"}, nil)
	if held != nil {
		held.Close()
		held = nil
		if got, err := os.ReadFile(missing); err == nil && strings.Contains(string(got), `"x"`) {
			t.Fatalf("the held file keeps the entry: %q", got)
		}
	}
}
