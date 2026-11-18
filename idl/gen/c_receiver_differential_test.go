package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The C receiver is checked against the generated Go receiver as the C
// decoder is against the Go decoder (c_differential_test.go): both drivers
// receive one input through handle primitives that answer every handle and
// map nothing, and print "ok <hex>" or "refused <word> <offset>". The
// document handle's value is 4, so a document naming 4 reads handle. The
// receive corpus (testdata/c/loan/receive) holds the device_span cases of
// architect ruling 2026-11-24, 4b: device parts that overlap, descend,
// overrun their mapping or have none.

const cReceiveDriverSource = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif
#include "receive_config.h"

static const unsigned char *cur;
static size_t cur_n;
static unsigned char nothing[1];

static int r_read(int64_t h, size_t limit, unsigned char *buf, size_t *n) {
    (void)h;
    if (cur_n > limit) return OA_HANDLE_EDOCUMENT;
    if (cur_n != 0) memcpy(buf, cur, cur_n);
    *n = cur_n;
    return 0;
}

static int r_no_inherit(int64_t h) {
    (void)h;
    return 0;
}

static int r_map(int64_t h, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out) {
    (void)h;
    (void)kind;
    (void)offset;
    out->data = nothing;
    out->length = length;
    out->private_[0] = out->private_[1] = NULL;
    return 0;
}

static void r_unmap(oa_handle_view *view) { (void)view; }

static void r_close(int64_t h) { (void)h; }

static const oa_handle_ops ops = {r_read, r_no_inherit, r_map, r_unmap, r_close};

int main(void) {
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
#endif
    for (;;) {
        unsigned char head[4];
        size_t n, length = 0, i;
        unsigned char *in;
        OA_RECEIVED got;
        char *out = NULL;
        int rc;
        if (fread(head, 1, 4, stdin) != 4) return 0;
        n = (size_t)head[0] | (size_t)head[1] << 8 | (size_t)head[2] << 16 | (size_t)head[3] << 24;
        in = (unsigned char *)malloc(n == 0 ? 1 : n);
        if (in == NULL || (n != 0 && fread(in, 1, n, stdin) != n)) return 1;
        cur = in;
        cur_n = n;
        rc = OA_RECEIVE(4, &ops, &got);
        if (rc != 0) {
            printf("refused %s %lu\n", OA_WORD(rc) != NULL ? OA_WORD(rc) : "enomem", (unsigned long)got.offset);
        } else {
            rc = OA_ENCODE(got.document, &out, &length);
            if (rc != 0) {
                printf("encode-refused %s\n", OA_WORD(rc) != NULL ? OA_WORD(rc) : "enomem");
            } else {
                printf("ok ");
                for (i = 0; i < length; i++) printf("%02x", (unsigned char)out[i]);
                printf("\n");
                free(out);
            }
            OA_RELEASE(&got);
        }
        free(in);
        fflush(stdout);
    }
}
`

const goReceiveDriverSource = `package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	rec "oadiff/rec"
)

type view struct{}

func (view) Bytes() []byte { return nil }
func (view) Unmap()        {}

type ops struct{ doc []byte }

func (o ops) ReadDocument(handle int64, limit int) ([]byte, error) {
	if len(o.doc) > limit {
		return nil, errors.New("longer than the limit")
	}
	return o.doc, nil
}
func (ops) NoInherit(int64) error { return nil }
func (ops) MapReadonly(int64, string, int64, int64) (rec.HandleView, error) {
	return view{}, nil
}
func (ops) Close(int64) {}

func main() {
	in := bufio.NewReader(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	for {
		var n uint32
		if binary.Read(in, binary.LittleEndian, &n) != nil {
			return
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(in, buf); err != nil {
			return
		}
		fmt.Fprintln(out, answer(buf))
		out.Flush()
	}
}

func answer(b []byte) (s string) {
	defer func() {
		if p := recover(); p != nil {
			s = fmt.Sprintf("panic %v", p)
		}
	}()
	got, err := rec.Receive@DOC@(4, ops{doc: b})
	var re *rec.ReceiveError
	var rf *rec.Refusal
	switch {
	case errors.As(err, &re):
		return "refused " + re.Word + " 0"
	case errors.As(err, &rf):
		return fmt.Sprintf("refused %s %d", rf.Word, rf.Offset)
	case err != nil:
		return "error " + err.Error()
	}
	defer got.Release()
	return "ok " + hex.EncodeToString(rec.Encode(got.@DOC@))
}
`

// startCReceiveDiff builds definition's Go and C receivers into the two
// receive drivers.
func startCReceiveDiff(tb testing.TB, definition string) *cDiff {
	tb.Helper()
	cc := findCCompiler(tb)
	dir := tb.TempDir()
	target := cTargetOf(tb, definition, dir)
	def, err := loadDefinition(definition)
	if err != nil {
		tb.Fatal(err)
	}
	r, err := receiverOf(def)
	if err != nil || r == nil {
		tb.Fatalf("%s declares no receiver: %v", definition, err)
	}
	p, P := target.prefix, strings.ToUpper(target.prefix)
	config := fmt.Sprintf("#define %sIMPLEMENTATION\n#include %q\n#define OA_RECEIVED %sreceived_%s\n#define OA_RECEIVE %sreceive_%s\n#define OA_RELEASE %sreceived_%s_release\n#define OA_ENCODE %sencode_%s\n#define OA_WORD %sword\n",
		P, target.header, p, target.doc, p, target.doc, p, target.doc, p, target.doc, p)
	include := target.include
	cWrite(tb, include, "receive_config.h", config)
	cWrite(tb, dir, "receive_driver.c", cReceiveDriverSource)
	cArgv := cc.build(tb, dir, include, filepath.Join(dir, "creceive.exe"), target.cSources(filepath.Join(dir, "receive_driver.c"))...)

	goSource, _ := namespacedOutput(backend{lang: "go", path: "go/rec/rec.go"}, def.Namespaces, "")
	module := filepath.Join(dir, "goreceive")
	body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(goSource)))
	if err != nil {
		tb.Fatal(err)
	}
	cWrite(tb, module, "go.mod", "module oadiff\n\ngo 1.22\n")
	cWrite(tb, module, "rec/rec.go", string(body))
	target.goDependency(tb, module)
	cWrite(tb, module, "main.go", strings.ReplaceAll(goReceiveDriverSource, "@DOC@", r.Doc.Name))
	goExe := filepath.Join(dir, "goreceive.exe")
	build := exec.Command("go", "build", "-o", goExe, ".")
	build.Dir = module
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		tb.Fatalf("go receive driver: %v\n%s", err, out)
	}
	return &cDiff{goDriver: startDriver(tb, []string{goExe}), cDriver: startDriver(tb, cArgv)}
}

// deviceLoan is a received loan of one weights mapping of length bytes and
// the device parts given as offset and length pairs.
func deviceLoan(length int64, spans ...[2]int64) []byte {
	parts := []string{fmt.Sprintf(`{"role":"weights","digest":"sha256:%s","length":%d,"delivery":"mapping","backing":"file","handle":10,"offset":0,"writable":false}`, strings.Repeat("cd", 32), length)}
	for i, s := range spans {
		parts = append(parts, fmt.Sprintf(`{"role":"weights","digest":"sha256:%s","length":%d,"delivery":"device","device":"vk_nt","handle":%d,"offset":%d,"writable":false}`, strings.Repeat("cd", 32), s[1], 100+i, s[0]))
	}
	return []byte(loanDoc(strings.Join(parts, ",")))
}

// generatedReceiveCases are the receive cases too large to keep as files.
func generatedReceiveCases() map[string][]byte {
	out := map[string][]byte{}
	const part = int64(2) << 30
	spans := func(n int) [][2]int64 {
		var s [][2]int64
		for i := 0; i < n; i++ {
			s = append(s, [2]int64{int64(i) * part, part})
		}
		return s
	}
	// 127 device parts of 2 GiB and their mapping are 128 parts; one more
	// device part is 129, past the decoder's bound.
	out["accept.device-127-parts"] = deviceLoan(127*part, spans(127)...)
	out["bad_value.129-parts"] = deviceLoan(128*part, spans(128)...)
	// The last of 127 ascending parts steps back one byte.
	last := spans(127)
	last[126][0]--
	out["bad_value.device-127th-overlaps"] = deviceLoan(127*part, last...)
	over := spans(127)
	out["bad_value.device-127th-overruns"] = deviceLoan(127*part-1, over...)
	return out
}

func TestCReceiverLoanAgreesWithGo(t *testing.T) {
	d := startCReceiveDiff(t, loanDefinition(t))
	cases := corpusCases(t, filepath.Join("testdata", "c", "loan", "receive"))
	if len(cases) < 30 {
		t.Fatalf("the receive corpus holds %d cases", len(cases))
	}
	for name, input := range generatedReceiveCases() {
		cases[name] = input
	}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	spans := 0
	for _, name := range names {
		got := d.both(t, name, cases[name])
		checkExpected(t, name, got)
		if strings.HasPrefix(got, "refused bad_value ") && strings.Contains(name, "device") {
			spans++
			if got != "refused bad_value 0" {
				t.Errorf("%s: a device_span refusal names byte 0, not %s", name, got)
			}
		}
	}
	if spans < 20 {
		t.Errorf("%d cases reach the device_span refusal", spans)
	}
	t.Logf("%d receive cases, %d device_span refusals", len(cases), spans)
}

// FuzzCReceiverLoanAgreesWithGo mutates received loans and requires the C
// receiver to answer as the Go receiver does, and to survive. Seeds are the
// receive corpus.
//
//	GOWORK=off go test -run '^$' -fuzz FuzzCReceiverLoanAgreesWithGo -fuzztime 3m
func FuzzCReceiverLoanAgreesWithGo(f *testing.F) {
	for _, input := range corpusCases(f, filepath.Join("testdata", "c", "loan", "receive")) {
		f.Add(input)
	}
	d := startCReceiveDiff(f, loanDefinition(f))
	f.Fuzz(func(t *testing.T, input []byte) {
		d.both(t, "fuzz", input)
	})
}
