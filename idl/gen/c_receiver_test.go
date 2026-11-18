package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCReceiverLoan builds the generated loan header into
// testdata/c/receiver_test.c, which drives the receiver through a fake
// oa_handle_ops table, and requires its "ok".
func TestCReceiverLoan(t *testing.T) {
	cc := findCCompiler(t)
	dir := t.TempDir()
	target := cTargetOf(t, loanDefinition(t), dir)
	source, err := os.ReadFile(filepath.Join("testdata", "c", "receiver_test.c"))
	if err != nil {
		t.Fatal(err)
	}
	cWrite(t, dir, "receiver_test.c", strings.Replace(string(source), `#include "rec.h"`, `#include "`+target.header+`"`, 1))
	argv := cc.build(t, dir, target.include, filepath.Join(dir, "receiver.exe"), target.cSources(filepath.Join(dir, "receiver_test.c"))...)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestCReceiverFollowsThePlan generates a receiver over other names: an open
// kind, a key-less region and two document handles, so nothing in the C
// receiver is written for loan's field names alone.
func TestCReceiverFollowsThePlan(t *testing.T) {
	def := mustParse(t, `encoding json { escape="minimal" indent="0" map_keys="utf8-bytes" numbers="integer-decimal" opaque="verbatim" terminator="none" duplicate_keys="last" depth_limit="8" }
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: depth_exceeded(stage="grammar")
 6: duplicate_field(stage="structure")
 7: unknown_field(stage="structure")
 8: missing_field(stage="structure")
 9: bad_enum(stage="structure")
 10: bad_value(stage="structure")
 11: trailing_bytes(stage="document")
}
enum Way { 1: plain 2: shared }(unknown="refuse",reader="act")
enum Store { 1: section }(unknown="grant",reader="display")
struct Piece {
 1: required Way way
 2: required i64 fd(local="handle")
 3: required i64 at(range="0..")
 4: required i64 size(range="0..")
 5: optional Store store(omit="zero")
}(unknown_fields="refuse",map="fd at size store",map_when="way=shared")
struct Bundle {
 1: required i64 first(local="handle")
 2: required list<Piece> pieces
 3: required i64 second(local="handle")
}(document="true",unknown_fields="refuse",receive="4096")
`)
	body, err := genC(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"int rec_receive_bundle(int64_t handle, const oa_handle_ops *ops, rec_received_bundle *out);",
		"int rec_received_bundle_mapped(const rec_received_bundle *received, size_t index, const void **data, uint64_t *length);",
		"rc = ops->read_document(handle, 4096, buf, &n);",
		"(*e_).way == REC_WAY_SHARED",
		"e_->store.length == 0",
		"e_->store.data",
		"h_ = d->first;",
		"h_ = d->second;",
		"if (d->first == h_) named_ = 1;",
		"if (h_ == handle) {",
		"if (read == NULL || h_ != *read) ops->close(h_);",
		"rec_drop_bundle_(ops, d, regions, &handle);",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the receiver lacks %q", want)
		}
	}
	if strings.Contains(body, "WORD_DUPLICATE;\n") || strings.Contains(body, "duplicate_key") {
		t.Error("a key-less region still checks duplicate keys, or a last-wins definition says duplicate_key")
	}
	cc := findCCompiler(t)
	dir := t.TempDir()
	cWrite(t, dir, "rec.h", body)
	cWrite(t, dir, "main.c", "#define REC_IMPLEMENTATION\n#include \"rec.h\"\nint main(void) { return 0; }\n")
	cc.build(t, dir, dir, filepath.Join(dir, "plan.exe"), filepath.Join(dir, "main.c"))
}
