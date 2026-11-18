package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A keyed method that names an older one, and a declared wait, in a
// contract the generator has never seen.
const olderContract = `
enum HoldOutcome {1: held 2: refused}(unknown="refuse")
struct HoldResult {
  1:required HoldOutcome outcome
  2:optional string id(omit="absent")
}(document="true",unknown_fields="refuse")
service Holds {
  HoldResult Take(1:i64 amount,2:i64 wait_ms(range="0..9000"))(idempotent="false")
  HoldResult TakeKeyed(1:string key(length="16..128",pattern="request_key"),2:i64 amount,3:i64 wait_ms(range="0..9000"))(idempotency_key="key",older="Take")
}(wire_name="example.harbour/holds@1")
`

// An earlier receiver answers unknown_method before it acts, so the keyed
// call sends the older one once; any other error, an unclear one included,
// comes back and sends nothing more. The transport's own limit gains the
// call's declared wait.
func TestGeneratedGoKeyedCallFallsBackOnceAndWidensItsWait(t *testing.T) {
	s, err := parse(constraintHead + olderContract)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module older.unseen.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", genGo(s))
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoOlderTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const generatedGoOlderTest = `package rec

import (
	"errors"
	"testing"
	"time"
)

type earlier struct {
	methods []string
	waits   []time.Duration
	lost    bool
}

func (e *earlier) WithCallWait(wait time.Duration) any { e.waits = append(e.waits, wait); return e }

func (e *earlier) ExchangeFrame(frame []byte) ([]byte, error) {
	v, err := servicePayload(frame)
	if err != nil {
		return nil, err
	}
	e.methods = append(e.methods, v.Method)
	if e.lost {
		return nil, errors.New("connection lost after the send")
	}
	if v.Method == "TakeKeyed" {
		return serviceReply(v, "", DispatchError("unknown_method"))
	}
	return serviceReply(v, Raw(encOAHoldsTakeResult(nil, &oaHoldsTakeResult{Value: HoldResult{Outcome: HoldOutcomeHeld, ID: "h1"}}, 1)), nil)
}

func TestKeyedCallFallsBackOnce(t *testing.T) {
	key, err := NewIdempotencyKey()
	if err != nil {
		t.Fatal(err)
	}
	e := &earlier{}
	result, err := NewHoldsClient(e).TakeKeyed(key, 5, 2000)
	if err != nil || result.Outcome != HoldOutcomeHeld {
		t.Fatalf("fallback: %+v, %v", result, err)
	}
	if len(e.methods) != 2 || e.methods[0] != "TakeKeyed" || e.methods[1] != "Take" {
		t.Fatalf("sent %v, want TakeKeyed then Take once", e.methods)
	}
	if len(e.waits) != 2 || e.waits[0] != 2*time.Second || e.waits[1] != 2*time.Second {
		t.Fatalf("widened by %v, want the declared wait on each call", e.waits)
	}
}

func TestUnclearAnswerSendsNothingMore(t *testing.T) {
	e := &earlier{lost: true}
	if _, err := NewHoldsClient(e).TakeKeyed("abcdefghijklmnop", 5, 0); err == nil {
		t.Fatal("a lost reply read as an answer")
	}
	if len(e.methods) != 1 {
		t.Fatalf("sent %v after an unclear answer", e.methods)
	}
	if len(e.waits) != 0 {
		t.Fatalf("a zero wait widened the limit: %v", e.waits)
	}
}
`

// Every language's client sends the older method only on unknown_method and
// widens the transport by the declared wait.
func TestGeneratedClientsFallBackAndWidenInEveryLanguage(t *testing.T) {
	s, err := parse(constraintHead + olderContract)
	if err != nil {
		t.Fatal(err)
	}
	s.SharedRustTransport = true
	for _, c := range []struct {
		lang, src string
		want      []string
	}{
		{"python", genPy(s), []string{"def _with_call_wait(", "_with_call_wait(self._transport, wait_ms)", `if _older.code != "unknown_method":`, "return self.take(amount, wait_ms)", "def new_idempotency_key("}},
		{"javascript", genJS(s), []string{"function _withCallWait(", "_withCallWait(this._transport, waitMs)", `error.code === "unknown_method") return this.take(amount, waitMs);`, "export function newIdempotencyKey("}},
		{"rust", genRust(s), []string{"fn service_exchange_waiting<", "exchange_frame_waiting(", `if error.code == "unknown_method" {`, "return self.take(args.amount, args.wait_ms);"}},
		{"cpp", genCpp(s), []string{"auto with_call_wait(Transport& transport,std::int64_t wait_ms,int)", "detail::with_call_wait(transport_,args.wait_ms,0)", `if(older.code!="unknown_method")throw;return take(std::move(args.amount), std::move(args.wait_ms));`}},
	} {
		for _, w := range c.want {
			if !strings.Contains(c.src, w) {
				t.Errorf("%s lacks %q", c.lang, w)
			}
		}
	}
}

func TestOlderRefusesAMethodWithOtherArguments(t *testing.T) {
	_, err := parse(constraintHead + strings.Replace(olderContract, "HoldResult Take(1:i64 amount,", "HoldResult Take(1:string amount,", 1))
	if err == nil || !strings.Contains(err.Error(), "older Take takes amount") {
		t.Fatalf("older with another argument type: %v", err)
	}
}
