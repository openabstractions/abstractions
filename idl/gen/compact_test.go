package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// compactKAT is one value of every compact shape the profile carries, with
// its bytes worked by hand from Apache Thrift's compact protocol
// specification (THRIFT-110, doc/specs/thrift-compact-protocol.md): short and
// long field headers, both booleans, zigzag varints, binary, an enum, short
// and long list headers and nested structs.
const compactKAT = `namespace * kat
encoding thrift_compact {}
enum Color { red = 1, blue = 2 }(unknown="refuse")
struct Inner {
 1: required i32 n
}(unknown_fields="grant")
struct Outer {
 1: required bool flag
 2: required i32 small
 3: required i64 big
 4: required string name(length="1..8")
 5: optional binary data(omit="zero")
 6: optional Color color(omit="absent")
 7: optional list<i32> nums(omit="zero")
 8: optional Inner inner(omit="absent")
 9: required bool off
 20: optional i64 far(omit="absent")
 21: optional list<Inner> many(omit="zero")
 40: optional i32 jump(range="0..10",omit="absent")
}(unknown_fields="grant")
struct Strict {
 1: required i32 n
}(unknown_fields="refuse")
`

const compactKATHex = "11" + "1501" + "16d804" + "18026869" + "180200ff" + "1504" + "1935020406" +
	"1c15ac0200" + "12" + "b602" + "19fc0f" + "150000150000150000150000150000150000150000150000150000150000150000150000150000150000150000" +
	"05500a" + "00"

const compactKATGo = `package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"kat.test/kat"
)

func refused(data []byte, word string) {
	var v kat.Outer
	err := v.UnmarshalCompact(data)
	var r *kat.Refusal
	if !errors.As(err, &r) || r.Word != word {
		fmt.Printf("want %s for %x, got %v\n", word, data, err)
		os.Exit(1)
	}
}

func main() {
	color, inner, far, jump := kat.ColorBlue, kat.Inner{N: 150}, int64(1), int32(5)
	v := kat.Outer{Flag: true, Small: -1, Big: 300, Name: "hi", Data: []byte{0, 255}, Color: &color,
		Nums: []int32{1, 2, 3}, Inner: &inner, Far: &far, Many: make([]kat.Inner, 15), Jump: &jump}
	raw := v.AppendCompact(nil)
	fmt.Println(hex.EncodeToString(raw))
	var back kat.Outer
	if err := back.UnmarshalCompact(raw); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if !bytes.Equal(back.AppendCompact(nil), raw) || *back.Color != kat.ColorBlue || back.Inner.N != 150 || &back.Data[0] != &raw[12] {
		fmt.Println("round trip lost a value, or copied a binary field")
		os.Exit(1)
	}
	// A frame names its length, big-endian, before the body.
	frame := kat.AppendFrame([]byte{9}, &v)
	if frame[0] != 9 || int(frame[1])<<24|int(frame[2])<<16|int(frame[3])<<8|int(frame[4]) != len(raw) {
		fmt.Println("frame head")
		os.Exit(1)
	}
	body, err := kat.ReadFrame(bytes.NewReader(frame[1:]), nil, len(raw))
	if err != nil || !bytes.Equal(body, raw) {
		fmt.Println("frame body", err)
		os.Exit(1)
	}
	if _, err := kat.ReadFrame(bytes.NewReader(frame[1:]), nil, len(raw)-1); err == nil {
		fmt.Println("accepted a frame over its limit")
		os.Exit(1)
	}
	// A field this reader has never heard of is skipped, whatever its type:
	// double, map, set and nested struct included.
	unknown := append([]byte{}, raw[:len(raw)-1]...)
	unknown = append(unknown, 0x07, 0xa0, 0x01, 1, 2, 3, 4, 5, 6, 7, 8) // 80: double
	unknown = append(unknown, 0x1b, 0x02, 0x85, 0x01, 0x61, 0x02, 0x01, 0x62, 0x04) // 81: map<string,i32>
	unknown = append(unknown, 0x1a, 0x21, 0x01, 0x02) // 82: set<bool>
	unknown = append(unknown, 0x1c, 0x11, 0x00, 0x00) // 83: struct
	var skipped kat.Outer
	if err := skipped.UnmarshalCompact(unknown); err != nil || !bytes.Equal(skipped.AppendCompact(nil), raw) {
		fmt.Println("unknown fields", err)
		os.Exit(1)
	}
	var strict kat.Strict
	if err := strict.UnmarshalCompact([]byte{0x15, 0x02, 0x15, 0x02, 0x00}); err == nil {
		fmt.Println("strict accepted an unknown field")
		os.Exit(1)
	}
	refused(raw[:len(raw)-1], "malformed")
	refused(append(append([]byte{}, raw...), 0), "trailing_bytes")
	refused([]byte{0x11, 0x00}, "missing_field")
	refused([]byte{0x15, 0x01, 0x00}, "wrong_type")
	refused([]byte{0x11, 0x01, 0x02, 0x00}, "duplicate_field") // field 1 again in the long form
	refused([]byte{0x11, 0x15, 0x01, 0x16, 0x00, 0x18, 0x01, 0x61, 0x25, 0x06, 0x00}, "bad_enum")
	refused([]byte{0x11, 0x15, 0x01, 0x16, 0x00, 0x18, 0x00, 0x12, 0x00}, "bad_value")
	refused([]byte{0x11, 0x15, 0xff, 0xff, 0xff, 0xff, 0x7f, 0x00}, "malformed")
	deep := []byte{0x11, 0x15, 0x01, 0x16, 0x00, 0x18, 0x01, 0x61, 0x0c, 0xa0, 0x01}
	for i := 0; i < 70; i++ {
		deep = append(deep, 0x1c)
	}
	refused(deep, "depth_exceeded")
}
`

const compactKATCpp = `#include <kat/rec.h>
#include <cstdio>
#include <string>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

int main() {
#ifdef _WIN32
    _setmode(_fileno(stdout), _O_BINARY);  // LF, never CRLF
#endif
    kat::Outer v;
    v.flag = true;
    v.small = -1;
    v.big = 300;
    v.name = "hi";
    v.data = {0, 255};
    v.color = kat::Color::Blue;
    v.nums = {1, 2, 3};
    v.inner = kat::Inner{150};
    v.far = 1;
    v.many.resize(15);
    v.jump = 5;
    const std::string raw = kat::encode(v);
    for (unsigned char c : raw) std::printf("%02x", c);
    std::printf("\n");
    kat::Outer back;
    kat::decode(raw, back);
    if (kat::encode(back) != raw) return 1;
    try {
        kat::Strict strict;
        kat::decode(std::string("\x15\x02\x15\x02\x00", 5), strict);
        return 2;
    } catch (const kat::Refusal& r) {
        if (std::string(r.word) != "unknown_field") return 3;
    }
    try {
        kat::decode(raw.substr(0, raw.size() - 1), back);
        return 4;
    } catch (const kat::Refusal& r) {
        if (std::string(r.word) != "malformed") return 5;
    }
    std::string frame;
    kat::append_frame(frame, v);
    if (kat::frame_length(std::string_view(frame).substr(0, 4), raw.size()) != raw.size() || frame.substr(4) != raw) return 6;
    return 0;
}
`

func compactCxx(t *testing.T) string {
	cxx := os.Getenv("CXX")
	if cxx == "" {
		cxx, _ = exec.LookPath("g++")
	}
	if cxx == "" {
		t.Skip("C++ unavailable")
	}
	return cxx
}

func compactBuildCpp(t *testing.T, cxx, dir, source, exe string) {
	t.Helper()
	args := []string{"-std=c++17", "-Wall", "-Wextra", "-Werror", "-I", dir, filepath.Join(dir, source), "-o", exe}
	if base := strings.ToLower(filepath.Base(cxx)); base == "cl.exe" || base == "cl" {
		args = []string{"/nologo", "/std:c++17", "/EHsc", "/W4", "/WX", "/I" + dir, filepath.Join(dir, source), "/Fe:" + exe, "/Fo:" + filepath.Join(dir, "main.obj")}
	}
	if out, err := exec.Command(cxx, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func compactGenerate(t *testing.T, s *Definition, root string) {
	t.Helper()
	for lang, emit := range compactLanguages {
		body, err := emit(s)
		if err != nil {
			t.Fatal(err)
		}
		path, body := namespacedOutput(backend{lang: lang, path: compactPaths[lang]}, s.Namespaces, body)
		writeNamespaceFile(t, root, path, body)
	}
}

func TestCompactKnownAnswer(t *testing.T) {
	s, err := parse(compactKAT)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compactGenerate(t, s, dir)
	gomod := filepath.Join(dir, "go")
	writeNamespaceFile(t, gomod, "go.mod", "module kat.test\n\ngo 1.22\n")
	writeNamespaceFile(t, gomod, "cmd/main.go", compactKATGo)
	run := exec.Command("go", "run", "./cmd")
	run.Dir = gomod
	run.Env = append(os.Environ(), "GOWORK=off")
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != compactKATHex {
		t.Fatalf("Go wrote\n%s\nApache Thrift's compact protocol is\n%s", got, compactKATHex)
	}
	cxx := compactCxx(t)
	cpp := filepath.Join(dir, "cpp")
	writeNamespaceFile(t, cpp, "main.cpp", compactKATCpp)
	exe := filepath.Join(dir, "kat.exe")
	compactBuildCpp(t, cxx, cpp, "main.cpp", exe)
	out, err = exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := string(out); got != compactKATHex+"\n" {
		t.Fatalf("C++ wrote %q, want the same bytes as Go, LF-terminated", got)
	}
}

func TestCompactRefusesOutsideTheProfile(t *testing.T) {
	head := "namespace * bad\nencoding thrift_compact {}\n"
	for name, body := range map[string]string{
		"no wire name":            "struct A { 1: required i32 n }(unknown_fields=\"grant\")\nservice S { A Get() }",
		"oneway":                  "service S { oneway void Tell() }(wire_name=\"x/y@1\")",
		"bare bytes":              "service S { void Put(1: binary b) }(wire_name=\"x/y@1\")",
		"stream on text":          "service S { void Put(1: string s(stream=\"in\")) }(wire_name=\"x/y@1\")",
		"unbounded views":         "service S { void Put(1: list<binary> b(view=\"mapped\")) }(wire_name=\"x/y@1\")",
		"loan copy":               "struct Loan { 1: required i32 n }(unknown_fields=\"grant\")\nservice S { void Load(1: Loan l(view=\"loan\")) }(wire_name=\"x/y@1\")",
		"past a frame":            "struct Big { 1: required binary b(length=\"..2000000\") }(unknown_fields=\"grant\")\nservice S { void Put(1: Big b) }(wire_name=\"x/y@1\")",
		"record past a frame out": "struct Big { 1: required binary b(length=\"..2000000\") }(unknown_fields=\"grant\")\nservice S { void Put(1: list<Big> b(stream=\"out\")) }(wire_name=\"x/y@1\")",
		"events":                  "service S { void Run()(events=\"Nothing\") }(wire_name=\"x/y@1\")",
		"field stream":            "struct A { 1: optional binary b(omit=\"zero\",stream=\"out\") }(unknown_fields=\"grant\")",
		"map":                     "struct A { 1: optional map<string,string> m(omit=\"zero\") }(unknown_fields=\"grant\")",
		"json":                    "struct A { 1: required json j }(unknown_fields=\"grant\")",
		"descending ids":          "struct A { 2: required i32 a\n 1: required i32 b }(unknown_fields=\"grant\")",
		"pattern":                 "struct A { 1: required string a(pattern=\"no_control\") }(unknown_fields=\"grant\")",
		"wire spelling":           "enum E { a = 1(wire=\"x\") }(unknown=\"grant\")\nstruct A { 1: required E e }(unknown_fields=\"grant\")",
		"list of bools":           "struct A { 1: optional list<bool> b(omit=\"zero\") }(unknown_fields=\"grant\")",
		"absent list":             "struct A { 1: optional list<i32> b(omit=\"absent\") }(unknown_fields=\"grant\")",
		"refusal block":           "refusal {\n 1: malformed(stage=\"grammar\")\n}\nstruct A { 1: required i32 n }(unknown_fields=\"grant\")",
		"properties":              "",
	} {
		src := head + body
		if name == "properties" {
			src = "namespace * bad\nencoding thrift_compact { indent=\"2\" }\nstruct A { 1: required i32 n }(unknown_fields=\"grant\")"
		}
		if _, err := parse(src); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestCompactHandlerShapes generates a service with every parameter shape
// ([DEF-E11]) and builds the handler interfaces in Go and C++.
func TestCompactHandlerShapes(t *testing.T) {
	def, err := parse(`namespace * shapes
encoding thrift_compact {}
struct Step { 1: required i32 n(range="0..") }(unknown_fields="grant")
struct Out { 1: required i64 bytes(range="0..") }(unknown_fields="grant")
service Shapes {
 Out run(1: Step step, 2: string name(length="1..8"), 3: i32 count(range="0.."), 4: i64 at, 5: bool flag, 6: binary input(stream="in"), 7: binary output(stream="out"), 8: binary weights(view="mapped"), 9: list<binary> images(length="..4",view="mapped"), 10: binary frame(view="reserve"), 11: list<Step> steps(stream="in"), 12: list<Step> made(stream="out"))(events="Step")
 void stop()
}(wire_name="x/shapes@1")`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	compactGenerate(t, def, dir)
	gomod := filepath.Join(dir, "go")
	writeNamespaceFile(t, gomod, "go.mod", "module shapes.test\n\ngo 1.22\n")
	vet := exec.Command("go", "vet", "./...")
	vet.Dir = gomod
	vet.Env = append(os.Environ(), "GOWORK=off")
	if out, err := vet.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cpp := filepath.Join(dir, "cpp")
	writeNamespaceFile(t, cpp, "main.cpp", "#include <shapes/rec.h>\nint main() { return sizeof(shapes::Shapes) == 0; }\n")
	compactBuildCpp(t, compactCxx(t), cpp, "main.cpp", filepath.Join(dir, "shapes.exe"))
}
