package main

import (
	"os"
	"os/exec"
	"regexp"
	"testing"
)

// A made-up contract whose calls send or receive a secret field. The test
// build of the generated package notes every buffer and string its encoding
// and decoding make, and fails a secret encoding that outgrows its buffer;
// after each call no noted buffer, no frame sent and no reply received holds
// the secret, apart from the answer the caller got.
func TestGeneratedGoClientClearsSecretFrames(t *testing.T) {
	s, err := parse(constraintHead + `
enum LockOutcome {1: opened 2: calm 3: gap}(unknown="refuse")
struct LockKey {
  1:required binary secret(secret="true")
}(unknown_fields="refuse")
struct LockReading {
  1:required LockOutcome outcome
  2:required string mark
}(document="true",unknown_fields="refuse")
struct LockCopy {
  1:required LockKey key
  2:required string mark
}(unknown_fields="refuse")
service Locks {
  LockReading Open(1:LockKey key)
  LockReading Watch(1:string mark,2:LockKey key,3:i64 wait_ms(range="0..9000"))(readonly="true",parked="hook unchanged",parked_bounds="mark=..64",parked_answer="outcome=calm,mark=mark")
  LockCopy Peek(1:string mark)
  LockReading Count(1:string mark)
}(wire_name="example.harbour/locks@1")
`)
	if err != nil {
		t.Fatal(err)
	}
	code := genGo(s)
	for _, hook := range secretFrameAllocations {
		if hook.at.FindStringIndex(code) == nil && hook.required {
			t.Fatalf("the reader no longer allocates at %s", hook.at)
		}
		code = hook.at.ReplaceAllString(code, hook.noted)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module parked.secret.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", code)
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoSecretFramesTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// secretFrameAllocations are the places the generated encoder, reader and
// client make a buffer or string; the test build notes each one. The last
// fails a secret encoding that outgrows the buffer the call keeps, whose
// earlier arrays no note reaches.
var secretFrameAllocations = []struct {
	at       *regexp.Regexp
	noted    string
	required bool
}{
	{regexp.MustCompile(`return Raw\(r\.buf\[start:r\.pos\]\), nil`), "return Raw(noteString(string(r.buf[start:r.pos]))), nil", true},
	{regexp.MustCompile(`return string\(r\.buf\[start : end-1\]\), nil`), "return noteString(string(r.buf[start : end-1])), nil", true},
	{regexp.MustCompile(`return string\(out\), nil`), "return noteString(string(out)), nil", true},
	{regexp.MustCompile(`out := make\(\[\]byte, 0, end-1-start\)`), "out := noteBytes(make([]byte, 0, end-1-start))", true},
	{regexp.MustCompile(`out := make\(\[\]byte, 0, len\(text\)/4\*3\)`), "out := noteBytes(make([]byte, 0, len(text)/4*3))", true},
	{regexp.MustCompile(`\[\]byte\(payload\)`), "noteBytes([]byte(payload))", true},
	{regexp.MustCompile(`\[\]byte\(v\.Payload\)`), "noteBytes([]byte(v.Payload))", false},
	{regexp.MustCompile(`append\(\[\]byte\(nil\), r\.buf\[[^\]]*\]\.\.\.\)`), "noteBytes($0)", false},
	{regexp.MustCompile(`out := make\(\[\]byte, 0, \(\(len\(value\)\+2\)/3\)\*4\)`), "out := noteBytes(make([]byte, 0, ((len(value)+2)/3)*4))", true},
	{regexp.MustCompile(`return string\(out\)\n`), "return noteString(string(out))\n", true},
	{regexp.MustCompile(`grown := make\(\[\]byte, len\(out\), 2\*cap\(out\)\+n\)`), "grown := noteBytes(make([]byte, len(out), 2*cap(out)+n))", true},
	{regexp.MustCompile(`b := make\(\[\]byte, 0, n\)`), "b := noteBytes(make([]byte, 0, n))", false},
	{regexp.MustCompile(`func \(t \*secretFrames\) encoded\(buf, out \[\]byte\) \[\]byte \{`), "$0\n\tif unsafe.SliceData(out) != unsafe.SliceData(buf) {\n\t\tpanic(\"a secret encoding outgrew its buffer\")\n\t}", false},
}

const generatedGoSecretFramesTest = `package rec

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"unsafe"
)

// The secret on the wire and as the caller holds it.
var secretForms = [][]byte{[]byte("c2VjcmV0LWJ5dGVz"), []byte("secret-bytes")}

var noted [][]byte

func noteBytes(b []byte) []byte {
	noted = append(noted, b[:cap(b)])
	return b
}

func noteString(s string) string {
	noted = append(noted, unsafe.Slice(unsafe.StringData(s), len(s)))
	return s
}

type lockTransport struct {
	t     *testing.T
	sent  [][]byte
	reply []byte
}

func (x *lockTransport) carries(frame []byte, what string) {
	if !bytes.Contains(frame, secretForms[0]) {
		x.t.Fatalf("%s went out without the secret", what)
	}
	x.sent = append(x.sent, frame)
}

func (x *lockTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	x.carries(frame, "a plain send")
	return x.reply, errors.New("timed out")
}

// ExchangeFrameTimed builds the frame twice, as a retry does.
func (x *lockTransport) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	x.carries(frame, "the original frame")
	for try := 0; try < 2; try++ {
		out, err := timed(500)
		if err != nil {
			x.t.Fatal(err)
		}
		x.carries(out, "a timed send")
	}
	return x.reply, errors.New("deadline passed")
}

func (x *lockTransport) ExchangeFrameParkedContext(ctx context.Context, frame []byte, timed func(int64) ([]byte, error), park func(*int64) ([]byte, error)) ([]byte, bool, error) {
	x.carries(frame, "the original frame")
	for try := 0; try < 2; try++ {
		p, err := park(nil)
		if err != nil {
			x.t.Fatal(err)
		}
		x.carries(p, "a parked send")
	}
	return nil, true, nil
}

// replying answers every frame with a copy of reply, kept for the scan.
type replying struct {
	sent, replies [][]byte
	reply         string
}

func (p *replying) ExchangeFrame(frame []byte) ([]byte, error) {
	p.sent = append(p.sent, frame)
	out := []byte(p.reply)
	p.replies = append(p.replies, out)
	return out, nil
}

// noSecretLeft fails when a buffer the call made, sent or received still holds
// the secret; answer is the caller's own copy and stays.
func noSecretLeft(t *testing.T, what string, answer []byte, buffers ...[][]byte) {
	t.Helper()
	all := append([][]byte(nil), noted...)
	for _, set := range buffers {
		all = append(all, set...)
	}
	if len(all) == 0 {
		t.Fatalf("%s noted nothing", what)
	}
	for i, b := range all {
		if len(b) > 0 && len(answer) > 0 && unsafe.SliceData(b) == unsafe.SliceData(answer) {
			continue
		}
		for _, form := range secretForms {
			if bytes.Contains(b, form) {
				t.Fatalf("%s left the secret in buffer %d: %q", what, i, b)
			}
		}
	}
	noted = nil
}

func TestSecretFrames(t *testing.T) {
	key := LockKey{Secret: []byte("secret-bytes")}
	x := &lockTransport{t: t}
	noted = nil
	got, err := NewLocksClient(x).WithContext(t.Context()).Watch("m1", key, 9000)
	if err != nil || got.Outcome != LockOutcomeCalm {
		t.Fatalf("expired wait %+v, %v", got, err)
	}
	noSecretLeft(t, "an expired parked wait with a retry", nil, x.sent)
	x.sent = nil
	if _, err := NewLocksClient(x).WithContext(t.Context()).Watch("m1", key, 10); err == nil {
		t.Fatal("a failed timed send answered")
	}
	noSecretLeft(t, "a timed send with a resend", nil, x.sent)
	x.sent = nil
	if _, err := NewLocksClient(x).Open(key); err == nil {
		t.Fatal("a failed send answered")
	}
	noSecretLeft(t, "a failed plain send", nil, x.sent)
	x.sent = nil
	long := LockKey{Secret: append(bytes.Repeat([]byte("secret-bytes"), 900), "\x00\x01"...)}
	if _, err := NewLocksClient(x).WithContext(t.Context()).Watch(strings.Repeat("\x01", 64), long, 10); err == nil {
		t.Fatal("a failed timed send answered")
	}
	noSecretLeft(t, "a long secret and an escaped mark", nil, x.sent)

	refused := &replying{reply: ` + "`" + `{"version": 1, "service": "example.harbour/locks@1", "method": "Open", "ok": false, "payload": {"code": "handler_error", "message": "key secret-bytes refused"}}` + "`" + `}
	_, err = NewLocksClient(refused).Open(key)
	var se *ServiceError
	if !errors.As(err, &se) || se.Code != ServiceErrorCodeHandlerError || se.Message != "" {
		t.Fatalf("a service error passed its text on: %v", err)
	}
	noSecretLeft(t, "a refused call", nil, refused.sent, refused.replies)
	if string(key.Secret) != "secret-bytes" {
		t.Fatal("the caller's own copy changed")
	}

	for _, spelling := range []string{"c2VjcmV0LWJ5dGVz", ` + "`" + `\u00632VjcmV0LWJ5dGVz` + "`" + `} {
		peek := &replying{reply: ` + "`" + `{"version": 1, "service": "example.harbour/locks@1", "method": "Peek", "ok": true, "payload": {"value": {"key": {"secret": "` + "`" + ` + spelling + ` + "`" + `"}, "mark": "m2"}}}` + "`" + `}
		answer, err := NewLocksClient(peek).Peek("m2")
		if err != nil || string(answer.Key.Secret) != "secret-bytes" || answer.Mark != "m2" {
			t.Fatalf("an answered read %q, %q, %v", answer.Key.Secret, answer.Mark, err)
		}
		noSecretLeft(t, "an answered read", answer.Key.Secret, peek.sent, peek.replies)
		if string(answer.Key.Secret) != "secret-bytes" || answer.Mark != "m2" {
			t.Fatal("the answer changed after the call")
		}

		broken := &replying{reply: ` + "`" + `{"version": 1, "service": "example.harbour/locks@1", "method": "Peek", "ok": true, "payload": {"value": {"key": {"secret": "` + "`" + ` + spelling + ` + "`" + `"}, "mark": 7}}}` + "`" + `}
		if _, err := NewLocksClient(broken).Peek("m2"); err == nil {
			t.Fatal("a broken answer decoded")
		}
		noSecretLeft(t, "a decode error after the secret", nil, broken.sent, broken.replies)
	}
}
`

// The secret walk follows lists and nested records; the language admits no
// set, record map key, record map argument or record typedef.
func TestSecretWalkReachesListsMapsAndRecords(t *testing.T) {
	s, err := parse(constraintHead + `
struct Key {
  1:required binary secret(secret="true")
}(unknown_fields="refuse")
struct Holder {
  1:required list<Key> keys
}(unknown_fields="refuse")
struct Plain {
  1:required string name
}(document="true",unknown_fields="refuse")
service Probe {
  Plain ByList(1:list<Key> keys)
  Plain ByRecord(1:Holder h)
  Plain Neither(1:Plain p)
}(wire_name="example.harbour/probe@1")
`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ByList": true, "ByRecord": true, "Neither": false}
	for _, m := range s.Services[0].Methods {
		if got := s.methodCarriesSecret(m); got != want[m.Name] {
			t.Errorf("%s carries a secret: %v", m.Name, got)
		}
	}
}
