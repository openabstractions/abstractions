//go:build windows

package main

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	longChatKernel32       = windows.NewLazySystemDLL("kernel32.dll")
	procBeginUpdateRes     = longChatKernel32.NewProc("BeginUpdateResourceW")
	procUpdateRes          = longChatKernel32.NewProc("UpdateResourceW")
	procEndUpdateRes       = longChatKernel32.NewProc("EndUpdateResourceW")
	longChatHostOriginName = "opencode-long-chat.exe"
)

// longChatHostBootstrap is the single executable's main script: it loads the
// test file OA_SEA_MAIN names from disk, so node:test runs it as Node would.
const longChatHostBootstrap = `const { createRequire } = require('node:module');
const path = require('node:path');
const main = path.resolve(process.env.OA_SEA_MAIN);
createRequire(main)(main);
`

// longChatNode is the OpenCode provider's host program: Node built into a
// single executable application with its own version resource, as a packaged
// JavaScript application ships. The runtime keeps a script host's chats
// inline, and plain Node is one. The build needs postject, which
// OA_POSTJECT names (its dist/cli.js).
func longChatNode(t *testing.T) string {
	t.Helper()
	if host := os.Getenv("OA_LONG_CHAT_HOST"); host != "" {
		return host
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("the long-chat proof builds its host from Node, and node is not on PATH: %v", err)
	}
	postject := os.Getenv("OA_POSTJECT")
	if postject == "" {
		t.Fatal("the long-chat proof builds a Node single executable: set OA_POSTJECT to postject's dist/cli.js (npm postject, test-only)")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"boot.cjs": longChatHostBootstrap,
		"sea.json": `{"main":"boot.cjs","output":"blob","disableExperimentalSEAWarning":true}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) {
		command := exec.CommandContext(t.Context(), name, args...)
		command.Dir = dir
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run(node, "--experimental-sea-config", "sea.json")
	data, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(dir, longChatHostOriginName)
	if err := os.WriteFile(host, data, 0o700); err != nil {
		t.Fatal(err)
	}
	stampLongChatVersion(t, host)
	run(node, postject, host, "NODE_SEA_BLOB", "blob", "--sentinel-fuse", "NODE_SEA_FUSE_fce680ab2cc467b6e072b8b5df1996b2")
	t.Setenv("OA_LONG_CHAT_HOST", host)
	return host
}

// longChatCommand runs file's tests matching pattern in the host: the single
// executable passes its own arguments to its script, so Node's options travel
// in NODE_OPTIONS.
func longChatCommand(t *testing.T, cmd func(name string, args ...string) *exec.Cmd, file, pattern string) *exec.Cmd {
	c := cmd(longChatNode(t))
	c.Env = append(os.Environ(), "OA_SEA_MAIN="+file, "NODE_OPTIONS=--expose-gc --test-name-pattern="+pattern)
	return c
}

// stampLongChatVersion gives host a version resource of its own: product
// OpenAbstractions long-chat proof, original file name its own.
func stampLongChatVersion(t *testing.T, host string) {
	t.Helper()
	name, _ := windows.UTF16PtrFromString(host)
	h, _, callErr := procBeginUpdateRes.Call(uintptr(unsafe.Pointer(name)), 0)
	if h == 0 {
		t.Fatalf("BeginUpdateResource: %v", callErr)
	}
	info := lcNode("VS_VERSION_INFO", lcFixedFileInfo(),
		lcNode("StringFileInfo", nil, lcNode("040904b0", nil,
			lcNode("FileDescription", lcText("OpenAbstractions long-chat proof")),
			lcNode("InternalName", lcText("opencode-long-chat")),
			lcNode("OriginalFilename", lcText(longChatHostOriginName)),
			lcNode("ProductName", lcText("OpenAbstractions long-chat proof")))),
		lcNode("VarFileInfo", nil, lcNode("Translation", []byte{0x09, 0x04, 0xb0, 0x04}))).encode()
	const rtVersion, langEnUS = 16, 0x409
	if ok, _, callErr := procUpdateRes.Call(h, rtVersion, 1, langEnUS, uintptr(unsafe.Pointer(&info[0])), uintptr(len(info))); ok == 0 {
		procEndUpdateRes.Call(h, 1)
		t.Fatalf("UpdateResource: %v", callErr)
	}
	if ok, _, callErr := procEndUpdateRes.Call(h, 0); ok == 0 {
		t.Fatalf("EndUpdateResource: %v", callErr)
	}
}

func lcFixedFileInfo() []byte {
	b := make([]byte, 52)
	binary.LittleEndian.PutUint32(b[0:], 0xFEEF04BD)
	binary.LittleEndian.PutUint32(b[4:], 0x00010000)
	binary.LittleEndian.PutUint32(b[8:], 0x00010000)
	binary.LittleEndian.PutUint32(b[16:], 0x00010000)
	return b
}

type lcBlock struct {
	key      string
	value    []byte
	children []lcBlock
}

func lcNode(key string, value []byte, children ...lcBlock) lcBlock {
	return lcBlock{key: key, value: value, children: children}
}

func lcText(s string) []byte {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = binary.LittleEndian.AppendUint16(out, u)
	}
	return append(out, 0, 0)
}

func (n lcBlock) encode() []byte {
	out := make([]byte, 6)
	out = append(out, lcText(n.key)...)
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	valueLength := len(n.value)
	text := n.key != "VS_VERSION_INFO" && n.key != "Translation" && n.value != nil
	if text {
		valueLength /= 2
	}
	out = append(out, n.value...)
	for _, c := range n.children {
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		out = append(out, c.encode()...)
	}
	binary.LittleEndian.PutUint16(out, uint16(len(out)))
	binary.LittleEndian.PutUint16(out[2:], uint16(valueLength))
	if text || n.value == nil {
		binary.LittleEndian.PutUint16(out[4:], 1)
	}
	return out
}
