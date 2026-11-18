package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"reflect"
	"slices"

	identity "github.com/openabstractions/abstraction-identity"
)

func retainedProgramMembers() []oasetup.RetainedDraftMember {
	rules := []oasetup.RetainedDraftMember{
		{OldPath: "/registration", Path: "/registration", Old: "generation", Current: "epoch"},
		{OldPath: "/registration/spec", Path: "/registration/spec", Old: "hosts", Current: "servers"},
		{OldPath: "/legacy", Path: "/legacy", Old: "Generation", Current: "Epoch"},
		{OldPath: "/legacy/Spec", Path: "/legacy/Spec", Old: "Hosts", Current: "Servers"},
	}
	return append(rules, oasetup.RetainedManifestMembers("/registration/spec/applications/[]/manifest")...)
}

func applicationV3PriorCanonical(canonical []byte, original ...[]byte) []byte {
	rules := oasetup.RetainedManifestMembers("")
	var selected map[int]bool
	if len(original) != 0 {
		_, used, err := oasetup.RetainedDraftMembers(original[0], rules, true, nil)
		if err != nil {
			return nil
		}
		selected = used
	}
	prior, _, err := oasetup.RetainedDraftMembers(canonical, rules, false, selected)
	if err != nil {
		return nil
	}
	return prior
}

func registrationRetainedProgramPayload(raw []byte) ([]byte, error) {
	out, _, err := oasetup.RetainedDraftMembers(raw, retainedProgramMembers(), true, nil)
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
