package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// printWords writes the words OpenAbstractions shows for each request of
// the manifest at path (its first-use words, else the person's words for
// the action; the raw action when it has neither), in manifest order, as one
// JSON array of question grant lines. The Sandbox lane compares the question
// window's lines with them.
func printWords(path string, out io.Writer) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	m, err := registration.DecodeManifest(raw)
	if err != nil {
		return err
	}
	lines := [][]byte{}
	for _, r := range m.Requests {
		resource := r.Resource
		var name string
		if json.Unmarshal([]byte(r.Resource), &name) == nil {
			resource = name
		}
		words := r.Action
		if verb, object, ok := grants.FirstUseWordsTitled(r.Action, resource, nil); ok {
			words = strings.TrimSpace(verb + " " + object)
		} else if person, ok := grants.PersonWordsTitled(r.Action, resource, nil); ok {
			words = person
		}
		line, err := applications.ToJSON(applications.QuestionGrantLine{Words: words, Purpose: strings.Join(strings.Fields(r.Purpose), " ")})
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	_, err = out.Write(append(append(append([]byte("["), bytes.Join(lines, []byte(","))...), ']'), '\n'))
	return err
}
