package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The protected-source check compares a package's serve line without the
// models a person hosts on it. A --model or --model-content entry leaves the
// comparison only where the model host reads it as that flag with a full value.
func TestModelWordsLeaveOnlyWhereTheModelHostReadsThem(t *testing.T) {
	line := func(text string) []string { return strings.Fields(text) }
	base := "serve --endpoint {endpoint} --engine C:\\e\\llama-server.exe --engine-arg -ngl --engine-arg 99 --idle 10m"
	for _, c := range []struct {
		name, changed string
		same          bool
	}{
		{"hosted models", base + " --model chat=models/abc --model-content models/abc=sha256:01", true},
		{"the = spelling", base + " --model=chat=models/abc --model-content=models/abc=sha256:01", true},
		{"a launch word taken as a flag value", "serve --endpoint {endpoint} --engine C:\\e\\llama-server.exe --engine-arg -ngl --engine-arg 99 --idle --model --engine=C:\\other\\x.exe 10m", false},
		{"the word at the end without a value", base + " --model", false},
		{"a value that begins with -", base + " --model -chat=models/abc", false},
		{"a content value without its pin", base + " --model-content models/abc=", false},
		{"a word after --", base + " -- --model chat=models/abc", false},
	} {
		got := reflect.DeepEqual(withoutModelWords(line(base)), withoutModelWords(line(c.changed)))
		if got != c.same {
			t.Errorf("%s: lines compare equal = %v, want %v\n%v", c.name, got, c.same, withoutModelWords(line(c.changed)))
		}
	}
	// The model server takes the word after a flag the walk does not know
	// as that flag's value.
	unknown := base + " --home"
	if reflect.DeepEqual(withoutModelWords(line(unknown)), withoutModelWords(line(unknown+" --model chat=models/abc"))) {
		t.Error("a --model word after a flag the walk does not know left the compared line")
	}
	// A media line has no --model-content: the word stays where it stands.
	media := "serve --media-package --endpoint modelhost-media --set sha256:01"
	if reflect.DeepEqual(withoutModelWords(line(media)), withoutModelWords(line(media+" --model-content models/abc=sha256:01"))) {
		t.Error("a media line lost a --model-content word it does not read")
	}
	// The model host lines 0.9.0 and the 0.9.1 previews wrote still lose
	// their hosted models.
	for _, record := range []string{"modelhost-waiting-0.9.0.json", "modelhost-waiting-0.9.1-23.json", "modelhost-waiting-0.9.1-24.json", "modelhost-video-waiting-0.9.0.json"} {
		raw := recordArguments(t, record)
		var bare []string
		for i := 0; i < len(raw); i++ {
			if raw[i] == "--model" || raw[i] == "--model-content" {
				i++
				continue
			}
			bare = append(bare, raw[i])
		}
		if !reflect.DeepEqual(withoutModelWords(raw), withoutModelWords(bare)) {
			t.Errorf("%s: its hosted models change the compared line: %q", record, withoutModelWords(raw))
		}
	}
	// A 0.9.0 line hostArguments wrote keeps every launch word.
	old := hostArguments(hostSettings{engine: `C:\e\llama-server.exe`, idle: "10m"}, []hostedModel{{Name: "chat", Store: "models", Object: "abc"}}, nil)
	if !reflect.DeepEqual(withoutModelWords(old), withoutModelWords(hostArguments(hostSettings{engine: `C:\e\llama-server.exe`, idle: "10m"}, nil, nil))) {
		t.Fatalf("a hosted model changes the compared line: %v", withoutModelWords(old))
	}
}

// recordArguments is the first provider line of a golden registration record.
func recordArguments(t *testing.T, record string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", record))
	if err != nil {
		t.Fatal(err)
	}
	var shape struct {
		Registration registration.Registration `json:"registration"`
	}
	text := strings.NewReplacer("{tools_json}", `C:\\OA\\tools`, "{runtime_json}", `C:\\OA\\tools\\oa.exe`).Replace(string(raw))
	if err := json.Unmarshal([]byte(text), &shape); err != nil {
		t.Fatal(err)
	}
	return shape.Registration.Spec.Providers[0].Arguments
}
