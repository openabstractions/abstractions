package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The reasons the registration code answers, the table and the
// documentation of Change in applications.thrift name the same words with the
// same sentences.
func TestRegistrationReasonsAreDocumented(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "openabstractions-flat", "abstraction-facade", "applications.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	change := regexp.MustCompile(`(?s)\nstruct Change \{.*?\}\(unknown_fields="refuse",doc="([^"]*)"\)`).FindSubmatch(raw)
	if change == nil {
		t.Fatal("struct Change carries no doc")
	}
	documented := map[string]string{}
	entry := regexp.MustCompile(`([a-z_]+(?::[a-z_]+)*): ([^:]*?\.)(?: |$)`)
	_, list, _ := strings.Cut(string(change[1]), "One of these words. ")
	for _, m := range entry.FindAllStringSubmatch(list, -1) {
		documented[m[1]] = m[2]
	}
	for word, sentence := range registrationReasons {
		if documented[word] != sentence {
			t.Errorf("%s: documented %q, table %q", word, documented[word], sentence)
		}
	}
	for word := range documented {
		if _, ok := registrationReasons[word]; !ok {
			t.Errorf("%s is documented and answered by no code", word)
		}
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	answered := map[string]bool{receiveNamePending: true}
	literal := map[string]bool{receiveNamePending: true}
	call := regexp.MustCompile(`applicationV3Change\(wire\.ApplicationOutcome\w+, "([^"]+)"\)`)
	refusal := regexp.MustCompile(`return (?:wire\.ApplicationOutcome\w+, )?"([a-z_]+)"(?:, "")?\n`)
	quoted := regexp.MustCompile(`"([a-z_:]+)"`)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "registration_reasons.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllSubmatch(src, -1) {
			answered[string(m[1])] = true
		}
		switch name {
		case "runtime_receive_grant.go", "protected_names.go":
			for _, m := range refusal.FindAllSubmatch(src, -1) {
				answered[string(m[1])] = true
			}
		}
		for _, m := range quoted.FindAllSubmatch(src, -1) {
			literal[string(m[1])] = true
		}
	}
	var missing []string
	for word := range answered {
		if _, ok := registrationReasons[word]; !ok {
			missing = append(missing, word)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("answered and not in the table: %v", missing)
	}
	for word := range registrationReasons {
		if !literal[word] {
			t.Errorf("%s is in the table and no code answers it", word)
		}
	}
}
