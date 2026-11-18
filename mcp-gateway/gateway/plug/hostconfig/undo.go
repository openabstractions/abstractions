package hostconfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/hostconfig/jsonc"
)

// Document is a settings file read by JSON or TOML.
type Document interface {
	Bytes() []byte
	Find(path ...string) (any, bool, error)
	With(path []string, value any) ([]byte, error)
	Without(path []string) ([]byte, error)
	WithEntry(path []string, value any) ([]byte, error)
	WithoutEntry(path []string, value any) ([]byte, error)
}

// Undo is what an integration added to a list a person owns: each entry it
// added, each entry the person had before it, which it never takes out, and
// the container it made. It lives in the integration's own state folder.
type Undo struct {
	Added  []string `json:"added"`
	Before []string `json:"before"`
	// Pending are the entries an add is about to write, and PendingAfter
	// the hash of the file it writes. They count as added only while the
	// file still hashes to PendingAfter.
	Pending      []string `json:"pending,omitempty"`
	PendingAfter string   `json:"pendingAfter,omitempty"`
	// Made is what the integration created to hold its entries: "file" for
	// the file, the name of the first member of the list's path it created,
	// or empty. Removal takes it out again once it is empty.
	Made string `json:"made,omitempty"`
}

// Settled is the record as the file raw confirms it: its pending entries
// join Added when raw is the file the add wrote, and drop otherwise.
func (u Undo) Settled(raw []byte) Undo {
	if len(u.Pending) > 0 && u.PendingAfter == hash(raw) {
		u.Added = append(slices.Clone(u.Added), u.Pending...)
	}
	u.Pending, u.PendingAfter = nil, ""
	return u
}

func hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// entries returns the string entries of the list at path.
func entries(doc Document, path []string) ([]string, error) {
	value, ok, err := doc.Find(path...)
	if err != nil || !ok {
		return nil, err
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %v is not a list", ErrShape, path)
	}
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// AddEntries plans adding each of want missing from the list at path in
// doc, on top of the record saved. owned reports an entry present in the
// file that an earlier release of the integration added. It returns the new
// bytes, the record to save before writing them, and the record once they
// are written. With nothing missing, next is nil and pending is the record
// as the file confirms it.
func AddEntries(doc Document, path, want []string, saved Undo, owned func(string) bool) (next []byte, pending, written Undo, err error) {
	raw := doc.Bytes()
	present, err := entries(doc, path)
	if err != nil {
		return nil, Undo{}, Undo{}, err
	}
	earlier := saved.Settled(raw)
	record := Undo{Made: earlier.Made}
	var missing []string
	for _, entry := range want {
		switch {
		case !slices.Contains(present, entry):
			missing = append(missing, entry)
		case slices.Contains(earlier.Added, entry) || owned != nil && owned(entry):
			record.Added = append(record.Added, entry)
		default:
			record.Before = append(record.Before, entry)
		}
	}
	if len(missing) == 0 {
		return nil, record, record, nil
	}
	if raw == nil {
		record.Made = "file"
	} else {
		for i := range path {
			if _, ok, _ := doc.Find(path[:i+1]...); !ok {
				record.Made = path[i]
				break
			}
		}
	}
	next = raw
	for _, entry := range missing {
		if next, err = doc.WithEntry(path, entry); err != nil {
			return nil, Undo{}, Undo{}, err
		}
		if doc, err = reread(doc, next); err != nil {
			return nil, Undo{}, Undo{}, err
		}
	}
	pending, written = record, record
	pending.Pending, pending.PendingAfter = missing, hash(next)
	written.Added = append(slices.Clone(record.Added), missing...)
	return next, pending, written, nil
}

// reread reads next with the reader that read doc.
func reread(doc Document, next []byte) (Document, error) {
	if _, ok := doc.(*TOMLDocument); ok {
		return TOML(next)
	}
	return JSON(next)
}

// RemoveEntries plans taking out of the list at path each entry of want
// that the record names as added and that the person did not have before.
// Once the list is empty it also takes out the container the record made.
// It returns the new bytes and whether the file itself was the
// integration's and now holds an empty object; nil when nothing changes.
func RemoveEntries(doc Document, path, want []string, saved Undo) (next []byte, removeFile bool, err error) {
	u := saved.Settled(doc.Bytes())
	ours := func(entry string) bool {
		return slices.Contains(want, entry) && slices.Contains(u.Added, entry) && !slices.Contains(u.Before, entry)
	}
	changed := false
	for {
		present, err := entries(doc, path)
		if err != nil {
			return nil, false, err
		}
		i := slices.IndexFunc(present, ours)
		if i < 0 {
			break
		}
		next, err := doc.WithoutEntry(path, present[i])
		if err != nil {
			return nil, false, err
		}
		if doc, err = reread(doc, next); err != nil {
			return nil, false, err
		}
		changed = true
	}
	if !changed {
		return nil, false, nil
	}
	return withoutMade(doc, path, u.Made)
}

// withoutMade takes out the empty list at path and the containers above it
// up to the one made, each while it holds that one member only.
func withoutMade(doc Document, path []string, made string) ([]byte, bool, error) {
	raw := doc.Bytes()
	top := slices.Index(path, made)
	if made == "file" {
		top = 0
	}
	if top < 0 {
		return raw, false, nil
	}
	if left, _ := entries(doc, path); len(left) != 0 {
		return raw, false, nil
	}
	if value, _, _ := doc.Find(path...); value == nil || len(value.([]any)) != 0 {
		return raw, false, nil
	}
	target := path
	for j := len(path) - 1; j > top; j-- {
		if members(doc, path[:j]) != 1 {
			break
		}
		target = path[:j]
	}
	next, err := doc.Without(target)
	if err != nil {
		return nil, false, err
	}
	empty := bytes.Equal(bytes.TrimSpace(bytes.TrimPrefix(next, []byte("\uFEFF"))), []byte("{}"))
	return next, made == "file" && empty, nil
}

// members counts the members of the object at path.
func members(doc Document, path []string) int {
	value, _, _ := doc.Find(path...)
	if o, ok := value.(*jsonc.Ordered); ok {
		return len(o.Keys)
	}
	return -1
}

// ReadUndo reads the record at path. A missing record is empty; one that
// does not read names no entry, with one log line.
func ReadUndo(ctx context.Context, path string) (Undo, error) {
	raw, err := cas.ReadContext(ctx, path)
	if err != nil {
		return Undo{}, err
	}
	var u Undo
	if raw == nil {
		return u, nil
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		slog.WarnContext(ctx, "hostconfig undo record does not read; it names no entry", "file", path, "error", err.Error())
		return Undo{}, nil
	}
	return u, nil
}

// WriteUndo replaces the record at path whole and at once.
func WriteUndo(ctx context.Context, path string, u Undo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, _ := json.Marshal(u)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return cas.Change(path, func([]byte) ([]byte, error) { return append(raw, '\n'), nil })
}
