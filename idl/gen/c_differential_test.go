package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// The C header is checked against the generated Go codec, word for word and
// byte for byte: both are compiled into a driver that decodes one input,
// re-encodes it and prints "ok <hex>" or "refused <word> <offset>", and every
// input must get one answer from both. The drivers stay running and read
// length-prefixed inputs, so the fuzz target below can afford many.
//
// The C compiler is CC, else gcc on PATH, else MSVC cl through vcvars64.bat.
// OA_C_DIFF_WSL=1 builds and runs the C driver inside WSL with
// -fsanitize=address,undefined; the Windows gcc build traps on undefined
// behaviour (-fsanitize=undefined -fsanitize-trap=all) because MinGW has no
// AddressSanitizer runtime.

// loanDefinition is storage's loan.thrift, which abstraction-storage publishes.
func loanDefinition(t testing.TB) string {
	return privateInput(t, "..", "..", "openabstractions-flat", "abstraction-storage", "loan.thrift")
}

const featuresDefinition = "testdata/c/features.thrift"
const cTestRightsGoImport = "--go-import=rights=oadiff/rights"
const cTestRightsRecord = "-only=RefusalDetail,RefusalSource,RefusalDecision,RefusalAsk"

type cCompiler struct {
	name string   // gcc, cl or wsl
	path string   // the compiler, or the vcvars64.bat cl needs
	args []string // flags every driver build takes
}

func findCCompiler(tb testing.TB) cCompiler {
	tb.Helper()
	if os.Getenv("OA_C_DIFF_WSL") == "1" {
		return cCompiler{name: "wsl", path: "wsl", args: []string{"-std=c99", "-O1", "-g", "-Wall", "-Wextra", "-pedantic", "-Werror", "-fsanitize=address,undefined", "-fno-sanitize-recover=all", "-fno-omit-frame-pointer"}}
	}
	strict := []string{"-std=c99", "-O1", "-Wall", "-Wextra", "-pedantic", "-Werror"}
	if cc := os.Getenv("CC"); cc != "" {
		return cCompiler{name: "gcc", path: cc, args: strict}
	}
	if gcc, err := exec.LookPath("gcc"); err == nil {
		args := strict
		if runtime.GOOS == "windows" {
			args = append(args, "-fsanitize=undefined", "-fsanitize-trap=all")
		} else {
			args = append(args, "-fsanitize=address,undefined", "-fno-sanitize-recover=all")
		}
		return cCompiler{name: "gcc", path: gcc, args: args}
	}
	if runtime.GOOS == "windows" {
		for _, root := range []string{`C:\Program Files\Microsoft Visual Studio`, `C:\Program Files (x86)\Microsoft Visual Studio`} {
			matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "VC", "Auxiliary", "Build", "vcvars64.bat"))
			sort.Strings(matches)
			if len(matches) > 0 {
				return cCompiler{name: "cl", path: matches[len(matches)-1], args: []string{"/nologo", "/std:c11", "/W4", "/WX", "/wd4996"}}
			}
		}
	}
	tb.Skip("no C compiler: set CC, put gcc on PATH, or install MSVC")
	return cCompiler{}
}

// wslPath is a Windows path as WSL mounts it.
func wslPath(p string) string {
	p = filepath.ToSlash(p)
	if len(p) > 2 && p[1] == ':' {
		return "/mnt/" + strings.ToLower(p[:1]) + p[2:]
	}
	return p
}

// build compiles sources into exe with include on the include path, and
// answers the command that runs it.
func (c cCompiler) build(tb testing.TB, dir, include, exe string, sources ...string) []string {
	tb.Helper()
	var cmd *exec.Cmd
	switch c.name {
	case "wsl":
		args := append([]string{"-e", "gcc"}, c.args...)
		args = append(args, "-I", wslPath(include), "-o", wslPath(exe))
		for _, s := range sources {
			args = append(args, wslPath(s))
		}
		cmd = exec.Command(c.path, args...)
	case "cl":
		bat := filepath.Join(dir, "build.bat")
		line := fmt.Sprintf("@call \"%s\" >NUL\r\n@cl %s /I \"%s\" /Fe:\"%s\" /Fo:\"%s\\\\\" %s\r\n", c.path, strings.Join(c.args, " "), include, exe, dir, quoteAll(sources))
		if err := os.WriteFile(bat, []byte(line), 0o600); err != nil {
			tb.Fatal(err)
		}
		cmd = exec.Command("cmd", "/c", bat)
	default:
		args := append([]string(nil), c.args...)
		args = append(args, "-I", include, "-o", exe)
		args = append(args, sources...)
		cmd = exec.Command(c.path, args...)
	}
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("%s: %v\n%s", c.name, err, out)
	}
	if c.name == "wsl" {
		return []string{"wsl", "-e", wslPath(exe)}
	}
	return []string{exe}
}

func quoteAll(paths []string) string {
	var out []string
	for _, p := range paths {
		out = append(out, `"`+p+`"`)
	}
	return strings.Join(out, " ")
}

// cTarget is one definition's generated Go and C, built into two drivers.
type cTarget struct {
	include, header, prefix, doc string
	rightsC, rightsGo            string
}

func cTargetOf(tb testing.TB, definition, dir string) cTarget {
	tb.Helper()
	def, err := loadDefinition(definition)
	if err != nil {
		tb.Fatal(err)
	}
	args := []string{definition, dir, "go", "c"}
	target := cTarget{include: filepath.Join(dir, "c"), prefix: cPrefix(def), doc: snakeName(def.Document)}
	if len(def.Imports) != 0 {
		args = append(args, cTestRightsGoImport)
		rights := privateInput(tb, "..", "..", "openabstractions-flat", "abstraction-rights", "rights.thrift")
		if err := run([]string{rights, dir, "c", "go", "--named-codecs", cTestRightsRecord}, io.Discard); err != nil {
			tb.Fatal(err)
		}
		target.rightsC = filepath.Join(dir, "rights.c")
		target.rightsGo = filepath.Join(dir, "go", "abstraction", "rights", "api", "rec.go")
		cWrite(tb, dir, "rights.c", "#define ABSTRACTION_RIGHTS_API_IMPLEMENTATION\n#include <abstraction/rights/api/rec.h>\n")
	}
	if err := run(args, io.Discard); err != nil {
		tb.Fatal(err)
	}
	path, _ := namespacedOutput(backend{lang: "c", path: "c/rec.h"}, def.Namespaces, "")
	target.header = strings.TrimPrefix(path, "c/")
	return target
}

func (target cTarget) cSources(main string) []string {
	sources := []string{main}
	if target.rightsC != "" {
		sources = append(sources, target.rightsC)
	}
	return sources
}

func (target cTarget) goDependency(tb testing.TB, module string) {
	tb.Helper()
	if target.rightsGo != "" {
		body, err := os.ReadFile(target.rightsGo)
		if err != nil {
			tb.Fatal(err)
		}
		cWrite(tb, module, "rights/rec.go", string(body))
	}
}

const cDriverSource = `#include <stdio.h>
#include <stdlib.h>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif
#include "driver_config.h"

int main(void) {
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
#endif
    for (;;) {
        unsigned char head[4];
        size_t n, offset = 0, length = 0, i;
        unsigned char *in;
        OA_DOC *doc = NULL;
        char *out = NULL;
        int rc;
        if (fread(head, 1, 4, stdin) != 4) return 0;
        n = (size_t)head[0] | (size_t)head[1] << 8 | (size_t)head[2] << 16 | (size_t)head[3] << 24;
        in = (unsigned char *)malloc(n == 0 ? 1 : n);
        if (in == NULL || (n != 0 && fread(in, 1, n, stdin) != n)) return 1;
        rc = OA_DECODE(n == 0 ? NULL : in, n, &doc, &offset);
        if (rc != 0) {
            printf("refused %s %lu\n", OA_WORD(rc) != NULL ? OA_WORD(rc) : "enomem", (unsigned long)offset);
        } else {
            rc = OA_ENCODE(doc, &out, &length);
            if (rc != 0) {
                printf("encode-refused %s\n", OA_WORD(rc) != NULL ? OA_WORD(rc) : "enomem");
            } else {
                printf("ok ");
                for (i = 0; i < length; i++) printf("%02x", (unsigned char)out[i]);
                printf("\n");
                free(out);
            }
            OA_FREE(doc);
        }
        free(in);
        fflush(stdout);
    }
}
`

const goDriverSource = `package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	rec "oadiff/rec"
)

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
	v, err := rec.Decode(b)
	if err != nil {
		if r, ok := err.(*rec.Refusal); ok {
			return fmt.Sprintf("refused %s %d", r.Word, r.Offset)
		}
		return "error " + err.Error()
	}
	return "ok " + hex.EncodeToString(rec.Encode(v))
}
`

// cDriver is one running driver.
type cDriver struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func startDriver(tb testing.TB, argv []string) *cDriver {
	tb.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		tb.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		tb.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	d := &cDriver{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<20)}
	tb.Cleanup(func() {
		d.in.Close()
		// A driver ends at the end of its input with 0; a sanitizer's leak
		// report at exit ends it otherwise.
		if err := d.cmd.Wait(); err != nil {
			tb.Errorf("%s ended with %v", argv[len(argv)-1], err)
		}
	})
	return d
}

func (d *cDriver) answer(input []byte) (string, error) {
	var head [4]byte
	binary.LittleEndian.PutUint32(head[:], uint32(len(input)))
	if _, err := d.in.Write(append(head[:], input...)); err != nil {
		return "", err
	}
	line, err := d.out.ReadString('\n')
	return strings.TrimSuffix(line, "\n"), err
}

// cDiff is a definition's Go and C drivers side by side.
type cDiff struct {
	goDriver, cDriver *cDriver
}

func startCDiff(tb testing.TB, definition string) *cDiff {
	tb.Helper()
	cc := findCCompiler(tb)
	dir := tb.TempDir()
	target := cTargetOf(tb, definition, dir)
	P := strings.ToUpper(target.prefix)
	config := fmt.Sprintf("#define %sIMPLEMENTATION\n#include %q\n#define OA_DOC %s%s\n#define OA_DECODE %sdecode_%s\n#define OA_ENCODE %sencode_%s\n#define OA_FREE %s%s_free\n#define OA_WORD %sword\n",
		P, target.header, target.prefix, target.doc, target.prefix, target.doc, target.prefix, target.doc, target.prefix, target.doc, target.prefix)
	include := target.include
	cWrite(tb, include, "driver_config.h", config)
	cWrite(tb, dir, "driver.c", cDriverSource)
	cArgv := cc.build(tb, dir, include, filepath.Join(dir, "cdriver.exe"), target.cSources(filepath.Join(dir, "driver.c"))...)

	goSource, _ := namespacedOutput(backend{lang: "go", path: "go/rec/rec.go"}, parseDefinitionNamespaces(tb, definition), "")
	module := filepath.Join(dir, "godriver")
	body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(goSource)))
	if err != nil {
		tb.Fatal(err)
	}
	cWrite(tb, module, "go.mod", "module oadiff\n\ngo 1.22\n")
	cWrite(tb, module, "rec/rec.go", string(body))
	target.goDependency(tb, module)
	cWrite(tb, module, "main.go", goDriverSource)
	goExe := filepath.Join(dir, "godriver.exe")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", goExe, ".")
	build.Dir = module
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		tb.Fatalf("go driver: %v\n%s", err, out)
	}
	return &cDiff{goDriver: startDriver(tb, []string{goExe}), cDriver: startDriver(tb, cArgv)}
}

func parseDefinitionNamespaces(tb testing.TB, definition string) map[string]string {
	def, err := loadDefinition(definition)
	if err != nil {
		tb.Fatal(err)
	}
	return def.Namespaces
}

// both answers one input from both drivers, or fails when they disagree.
func (d *cDiff) both(tb testing.TB, name string, input []byte) string {
	tb.Helper()
	g, err := d.goDriver.answer(input)
	if err != nil {
		tb.Fatalf("%s: go driver: %v", name, err)
	}
	c, err := d.cDriver.answer(input)
	if err != nil {
		tb.Fatalf("%s: c driver stopped (a crash or a trap): %v", name, err)
	}
	if g != c {
		tb.Fatalf("%s: input %q\n go: %s\n  c: %s", name, clip(input), g, c)
	}
	return g
}

func clip(b []byte) []byte {
	if len(b) > 300 {
		return append(append([]byte(nil), b[:300]...), "..."...)
	}
	return b
}

// corpusCases reads a directory of <expect>.<name>.json files, expect being
// accept or the word the Go reader refuses with.
func corpusCases(tb testing.TB, dir string) map[string][]byte {
	tb.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		tb.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			tb.Fatal(err)
		}
		out[e.Name()] = b
	}
	return out
}

func expectation(name string) string {
	word, _, _ := strings.Cut(name, ".")
	if word == "accept" {
		return "ok"
	}
	return word
}

func checkExpected(t *testing.T, name, got string) {
	t.Helper()
	want := expectation(name)
	if want == "ok" && !strings.HasPrefix(got, "ok ") || want != "ok" && !strings.HasPrefix(got, "refused "+want+" ") {
		t.Errorf("%s: want %s, both readers said %s", name, want, got)
	}
}

// loanDoc is a valid Loan, with parts written in by the caller.
func loanDoc(parts string) string {
	return `{"id":"loan-1","model":"sha256:` + strings.Repeat("ab", 32) + `","parts":[` + parts + `],"lease":7,"residence":"memory","proven":true}`
}

func loanPart(role string, handle int) string {
	return fmt.Sprintf(`{"role":%q,"digest":"sha256:%s","length":4096,"delivery":"mapping","backing":"section","handle":%d,"offset":0,"writable":false}`, role, strings.Repeat("cd", 32), handle)
}

// generatedLoanCases are the cases too large or too regular to keep as files.
func generatedLoanCases() map[string][]byte {
	out := map[string][]byte{}
	base := loanDoc(loanPart("weights", 3))
	for _, size := range []int{65535, 65536, 65537} {
		out[fmt.Sprintf("accept.padded-%d", size)] = []byte(base + strings.Repeat(" ", size-len(base)))
	}
	out["wrong_type.deep-array-in-id"] = []byte(`{"id":` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + `}`)
	out["malformed.deep-object-in-part"] = []byte(loanDoc(strings.Repeat("{", 100)))
	out["number_spelling.thousand-digits"] = []byte(`{"lease":` + strings.Repeat("9", 1000) + `}`)
	out["bad_value.129-parts"] = []byte(loanDoc(strings.TrimSuffix(strings.Repeat(loanPart("weights", 3)+",", 129), ",")))
	var most []string
	for i := 0; i < 128; i++ {
		most = append(most, loanPart(fmt.Sprintf("part.%d", i), i))
	}
	out["accept.128-parts"] = []byte(loanDoc(strings.Join(most, ",")))
	out["bad_value.long-role"] = []byte(loanDoc(loanPart(strings.Repeat("r", 129), 3)))
	out["accept.longest-role"] = []byte(loanDoc(loanPart(strings.Repeat("r", 128), 3)))
	out["bad_string.long-string-bad-tail"] = []byte(`{"id":"` + strings.Repeat("x", 70000) + "\xff\"}")
	out["malformed.unterminated-long"] = []byte(`{"id":"` + strings.Repeat("\\n", 30000))
	for b := 0; b < 0x20; b++ {
		out[fmt.Sprintf("bad_string.control-%02x", b)] = []byte(`{"id":"a` + string(rune(b)) + `"}`)
	}
	return out
}

func TestCLoanAgreesWithGo(t *testing.T) {
	d := startCDiff(t, loanDefinition(t))
	cases := corpusCases(t, filepath.Join("testdata", "c", "loan"))
	if len(cases) < 40 {
		t.Fatalf("the loan corpus holds %d cases", len(cases))
	}
	for name, input := range generatedLoanCases() {
		cases[name] = input
	}
	words := map[string]int{}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		got := d.both(t, name, cases[name])
		checkExpected(t, name, got)
		if fields := strings.Fields(got); fields[0] == "refused" {
			words[fields[1]]++
		} else {
			words[fields[0]]++
		}
	}
	// Every word a Loan can reach. depth_exceeded and duplicate_key need an
	// opaque or granted value, which a Loan has none of; the features
	// definition reaches them.
	for _, w := range []string{"malformed", "bad_string", "number_spelling", "wrong_type", "duplicate_field", "unknown_field", "missing_field", "bad_enum", "bad_value", "trailing_bytes"} {
		if words[w] == 0 {
			t.Errorf("no loan case reaches %s", w)
		}
	}
	accepted := 0
	for name, input := range cases {
		if expectation(name) == "ok" {
			accepted++
			// What both encoders wrote reads back to the same bytes.
			got := d.both(t, name, input)
			again, _ := hex.DecodeString(strings.TrimPrefix(got, "ok "))
			if back := d.both(t, name+" re-read", again); back != got {
				t.Errorf("%s: the encoding does not read back to itself: %s", name, back)
			}
		}
	}
	t.Logf("%d loan cases, %d accepted, words %v", len(cases), accepted, words)
}

func TestCSharedCorpusAgreesWithGo(t *testing.T) {
	d := startCDiff(t, loanDefinition(t))
	cases := corpusCases(t, filepath.Join("..", "test", "corpus"))
	for name, input := range cases {
		d.both(t, name, input)
	}
	t.Logf("%d shared corpus documents read as Loan by both readers", len(cases))
}

func TestCFeaturesAgreeWithGo(t *testing.T) {
	d := startCDiff(t, featuresDefinition)
	cases := corpusCases(t, filepath.Join("testdata", "c", "features"))
	nest := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	inner := `"inner":{"small":1,"x":%s}`
	base := `{"magic":7,"tags":[],"colors":[],"inners":[],"default":"",` + inner + `}`
	// The document is depth 1 and inner depth 2, so a granted member holds four
	// more levels under depth_limit 6.
	cases["accept.granted-depth-6"] = []byte(fmt.Sprintf(base, nest(4)))
	cases["depth_exceeded.granted-depth-7"] = []byte(fmt.Sprintf(base, nest(5)))
	cases["depth_exceeded.granted-object-depth-7"] = []byte(fmt.Sprintf(base, strings.Repeat(`{"a":`, 5)+"1"+strings.Repeat("}", 5)))
	said := map[string]bool{}
	for name, input := range cases {
		got := d.both(t, name, input)
		checkExpected(t, name, got)
		if fields := strings.Fields(got); fields[0] == "refused" {
			said[fields[1]] = true
		}
		if strings.HasPrefix(got, "ok ") {
			again, _ := hex.DecodeString(strings.TrimPrefix(got, "ok "))
			if back := d.both(t, name+" re-read", again); back != got {
				t.Errorf("%s: the encoding does not read back to itself: %s", name, back)
			}
		}
	}
	def, err := parse(string(mustRead(t, featuresDefinition)))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range def.Words() {
		if !said[w] {
			t.Errorf("no features case reaches %s", w)
		}
	}
	t.Logf("%d features cases", len(cases))
}

// FuzzCLoanAgreesWithGo mutates loan documents and requires the C reader to
// answer as the Go reader does, and to survive. Seeds are the loan corpus.
//
//	GOWORK=off go test -run '^$' -fuzz FuzzCLoanAgreesWithGo -fuzztime 3m
func FuzzCLoanAgreesWithGo(f *testing.F) {
	for _, input := range corpusCases(f, filepath.Join("testdata", "c", "loan")) {
		f.Add(input)
	}
	d := startCDiff(f, loanDefinition(f))
	f.Fuzz(func(t *testing.T, input []byte) {
		d.both(t, "fuzz", input)
	})
}

// cWrite writes body at root/path, making its folders.
func cWrite(tb testing.TB, root, path, body string) {
	tb.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
		tb.Fatal(err)
	}
}

func mustRead(tb testing.TB, path string) []byte {
	tb.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}
