package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var cppInclude = regexp.MustCompile(`(?m)^\s*#\s*include\s*<([^>]+)>`)

// A generated C++ record header includes only the record headers of the
// definitions whose types it uses and standard headers. The identity
// runtime's frame header and new_idempotency_key live in the keyed
// definition's client header (ruling AP 3), so a records-only build such as
// AppModel never reaches the IPC tree.
func TestCppRecordHeaderIncludesOnlyRecordHeaders(t *testing.T) {
	for _, c := range []struct {
		definition, dir string
		records     []string
	}{
		{"abstraction-job/acceptance.thrift", "abstraction/job/acceptance", nil},
		{"abstraction-facade/applications.thrift", "abstraction/facade/applications", []string{
			"abstraction/facade/appmodel/rec.h", "abstraction/facade/rec.h",
			"abstraction/facade/registration/rec.h", "abstraction/job/acceptance/rec.h"}},
	} {
		t.Run(c.definition, func(t *testing.T) {
			out := t.TempDir()
			var report bytes.Buffer
			if err := run([]string{productionFile(t, c.definition), out, "cpp", "--named-codecs"}, &report); err != nil {
				t.Fatal(err)
			}
			rec, err := os.ReadFile(filepath.Join(out, "cpp", filepath.FromSlash(c.dir), "rec.h"))
			if err != nil {
				t.Fatal(err)
			}
			var records []string
			for _, m := range cppInclude.FindAllStringSubmatch(string(rec), -1) {
				switch name := m[1]; {
				case strings.HasSuffix(name, "/rec.h"):
					records = append(records, name)
				case strings.Contains(name, "/") || strings.Contains(name, "."):
					t.Errorf("rec.h includes %s", name)
				}
			}
			if strings.Join(records, " ") != strings.Join(c.records, " ") {
				t.Errorf("rec.h record includes = %v, want %v", records, c.records)
			}
			if bytes.Contains(rec, []byte("new_idempotency_key")) || bytes.Contains(rec, []byte("__has_include")) {
				t.Error("rec.h carries the client key helper")
			}
			client, err := os.ReadFile(filepath.Join(out, "cpp", filepath.FromSlash(c.dir), "client.h"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"#include <" + c.dir + "/rec.h>", "#include <abstraction/ipc/frame.hpp>", "inline std::string new_idempotency_key()"} {
				if !bytes.Contains(client, []byte(want)) {
					t.Errorf("client.h lacks %q", want)
				}
			}
			var paths bytes.Buffer
			if err := run([]string{productionFile(t, c.definition), "--paths", "cpp"}, &paths); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(paths.String(), "cpp/"+c.dir+"/client.h\n") {
				t.Errorf("--paths omits client.h:\n%s", paths.String())
			}
		})
	}
}
