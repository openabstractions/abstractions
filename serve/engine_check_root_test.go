package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEngineCheckNamesAPackageRootsBeginnerFaults checks a package root
// with the faults a first package has: a declaration naming a program the
// folder lacks, a file whose SHA-256 differs, a listed file that is gone
// and a file the list leaves out. Each is one plain sentence, and no
// runtime starts.
func TestEngineCheckNamesAPackageRootsBeginnerFaults(t *testing.T) {
	root := t.TempDir()
	shipped, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "sdcpp", "manifest"), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(packageDeclarationFile, string(shipped))
	write("models.json", "{}\n")
	write("notes.txt", "my notes\n")
	writeSumsFor(t, root, packageDeclarationFile, "models.json")
	sums, err := os.ReadFile(filepath.Join(root, packageRootSums))
	if err != nil {
		t.Fatal(err)
	}
	write(packageRootSums, string(sums)+strings.Repeat("0", 64)+"  gone.zip\n")
	write("models.json", "{\"changed\": true}\n")

	var out, diagnostics strings.Builder
	runErr := engineCommand([]string{"check", root, "--json"}, &out, &diagnostics)
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
	}
	if runErr == nil {
		t.Error("engine check exited 0 with failed cases")
	}
	reasons := map[string]engineCase{}
	for _, c := range report.Cases {
		reasons[c.Case] = c
	}
	for name, want := range map[string][]string{
		caseRootFiles: {"models.json differs from SHA256SUMS", "SHA256SUMS lists gone.zip, and the folder has no such file.",
			"notes.txt is in the folder and not in SHA256SUMS."},
		caseRootDeclaration: {`declaration.json names the program "sdcpp-provider.exe", and the folder has no file of that name.`},
	} {
		got := reasons[name]
		if got.Result != engineFail {
			t.Errorf("%s: %s %s, want FAIL", name, got.Result, got.Reason)
		}
		for _, sentence := range want {
			if !strings.Contains(got.Reason, sentence) {
				t.Errorf("%s: %q lacks %q", name, got.Reason, sentence)
			}
		}
	}
}

// writeSumsFor writes root's SHA256SUMS for names.
func writeSumsFor(t *testing.T, root string, names ...string) {
	t.Helper()
	var b strings.Builder
	for _, name := range names {
		sum, err := rootFileSHA256(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(sum + "  " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(root, packageRootSums), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
