package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"

	identity "github.com/openabstractions/abstraction-identity"
)

type retainedDraftMember struct{ oldPath, path, old, current string }

func retainedManifestMembers(prefix string) []retainedDraftMember {
	return []retainedDraftMember{
		{prefix, prefix, "profiles", "choosers"},
		{prefix + "/needs/models/[]", prefix + "/needs/models/[]", "profile", "modality"},
		{prefix + "/profiles/entries/[]", prefix + "/choosers/entries/[]", "profile", "modality"},
		{prefix + "/host", prefix + "/host", "readiness_timeout_ms", "readiness_deadline_ms"},
	}
}

func retainedProgramMembers() []retainedDraftMember {
	rules := []retainedDraftMember{
		{"/registration", "/registration", "generation", "epoch"},
		{"/registration/spec", "/registration/spec", "hosts", "servers"},
		{"/legacy", "/legacy", "Generation", "Epoch"},
		{"/legacy/Spec", "/legacy/Spec", "Hosts", "Servers"},
	}
	return append(rules, retainedManifestMembers("/registration/spec/applications/[]/manifest")...)
}

// Rewrite only private retained schema member tokens, preserving opaque JSON,
// values, spacing and canonical field order. Current generated codecs validate
// the unchanged values and bounds. Public incoming codecs have no aliases.
func retainedDraftMembers(raw []byte, rules []retainedDraftMember, prior bool, selected map[int]bool) ([]byte, map[int]bool, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	type replacement struct {
		start, end int
		value      string
	}
	var edits []replacement
	used := map[int]bool{}
	var walk func(string, int) error
	walk = func(path string, depth int) error {
		if depth > 1000 {
			return errors.New("depth")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				before := int(d.InputOffset())
				token, err := d.Token()
				if err != nil {
					return err
				}
				key, ok := token.(string)
				if !ok || seen[key] {
					return errors.New("duplicate member")
				}
				seen[key] = true
				end := int(d.InputOffset())
				start := before + bytes.IndexByte(raw[before:end], '"')
				next := key
				for i, rule := range rules {
					if selected != nil && !selected[i] {
						continue
					}
					if prior && path == rule.oldPath && key == rule.old {
						next = rule.current
						used[i] = true
					}
					if !prior && path == rule.path && key == rule.current {
						next = rule.old
						used[i] = true
					}
				}
				if next != key {
					edits = append(edits, replacement{start, end, `"` + next + `"`})
				}
				if err := walk(path+"/"+key, depth+1); err != nil {
					return err
				}
			}
			_, err = d.Token()
			for _, rule := range rules {
				if (path == rule.path || path == rule.oldPath) && seen[rule.old] && seen[rule.current] {
					return errors.New("renamed member collision")
				}
			}
			return err
		case json.Delim('['):
			for d.More() {
				if err := walk(path+"/[]", depth+1); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		return nil, nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, nil, errors.New("trailing retained input")
	}
	if len(edits) == 0 {
		return raw, used, nil
	}
	var out []byte
	last := 0
	for _, edit := range edits {
		out = append(out, raw[last:edit.start]...)
		out = append(out, edit.value...)
		last = edit.end
	}
	out = append(out, raw[last:]...)
	return out, used, nil
}

func applicationV3RenameMembers(raw []byte, prior bool) ([]byte, bool) {
	out, used, err := retainedDraftMembers(raw, retainedManifestMembers(""), prior, nil)
	if err != nil {
		return raw, false
	}
	return out, len(used) != 0
}

// Retained display reads preserve original signed bytes and historical digest.
// Native source admission continues to use the current closed codec.
func applicationV3RetainedManifest(raw []byte) ([]byte, bool) {
	return applicationV3RenameMembers(raw, true)
}

func applicationV3PriorCanonical(canonical []byte, original ...[]byte) []byte {
	rules := retainedManifestMembers("")
	var selected map[int]bool
	if len(original) != 0 {
		_, used, err := retainedDraftMembers(original[0], rules, true, nil)
		if err != nil {
			return nil
		}
		selected = used
	}
	prior, _, err := retainedDraftMembers(canonical, rules, false, selected)
	if err != nil {
		return nil
	}
	return prior
}

func registrationRetainedProgramPayload(raw []byte) ([]byte, error) {
	out, _, err := retainedDraftMembers(raw, retainedProgramMembers(), true, nil)
	return out, err
}

// retainedCodeFields are identity.Code's members in field order, each with
// the JSON encoding of its zero value.
var retainedCodeFields = func() (fields []struct{ name, zero string }) {
	t := reflect.TypeFor[identity.Code]()
	for i := range t.NumField() {
		f := t.Field(i)
		zero, err := json.Marshal(reflect.Zero(f.Type).Interface())
		if err != nil || !f.IsExported() || f.Tag.Get("json") != "" {
			panic("identity.Code: retained member " + f.Name)
		}
		fields = append(fields, struct{ name, zero string }{f.Name, string(zero)})
	}
	return fields
}()

// retainedCodeMembers completes each code signing identity a retained record
// keeps in an earlier identity.Code layout. Records written before the
// publisher subject fields (2026-11-23, 0.8.1 and earlier) lack them, and a
// strict read compares the record with its canonical encoding. An object whose
// members start with Subject, Issuer, Trusted and Status and continue as an
// in-order subset of Code's fields gains each missing field at its zero value,
// in field order: the value a decoder gives a missing member. Values,
// spacing and every other member stay as written. ok is false when no object
// needed a member.
func retainedCodeMembers(raw []byte) ([]byte, bool) {
	index := map[string]int{}
	for i, f := range retainedCodeFields {
		index[f.name] = i
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	type insertion struct {
		at   int
		text string
	}
	var inserts []insertion
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 1000 {
			return errors.New("depth")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'):
			var keys []string
			ends := map[string]int{}
			for d.More() {
				token, err := d.Token()
				if err != nil {
					return err
				}
				key, ok := token.(string)
				if _, seen := ends[key]; !ok || seen {
					return errors.New("duplicate member")
				}
				if err := walk(depth + 1); err != nil {
					return err
				}
				keys = append(keys, key)
				ends[key] = int(d.InputOffset())
			}
			if _, err := d.Token(); err != nil {
				return err
			}
			if len(keys) < 4 || len(keys) >= len(retainedCodeFields) || keys[0] != "Subject" || keys[1] != "Issuer" || keys[2] != "Trusted" || keys[3] != "Status" {
				return nil
			}
			last := -1
			for _, key := range keys {
				i, ok := index[key]
				if !ok || i <= last {
					return nil
				}
				last = i
			}
			previous := ""
			for _, f := range retainedCodeFields {
				if _, present := ends[f.name]; present {
					previous = f.name
					continue
				}
				inserts = append(inserts, insertion{ends[previous], `,"` + f.name + `":` + f.zero})
			}
			return nil
		case json.Delim('['):
			for d.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		}
		return nil
	}
	if walk(0) != nil {
		return raw, false
	}
	if _, err := d.Token(); err != io.EOF || len(inserts) == 0 {
		return raw, false
	}
	// Nested objects close first; every insertion is at a member's end, so
	// sorting by offset keeps each object's fields in field order.
	slices.SortStableFunc(inserts, func(a, b insertion) int { return a.at - b.at })
	out := make([]byte, 0, len(raw)+len(inserts)*24)
	last := 0
	for _, insert := range inserts {
		out = append(out, raw[last:insert.at]...)
		out = append(out, insert.text...)
		last = insert.at
	}
	return append(out, raw[last:]...), true
}
