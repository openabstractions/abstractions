//go:build windows

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// gatewayClientEnv turns the test binary into an Ollama client of the
// gateway address it names: one non-streaming POST /api/chat, then the
// status on the first line and the body after it.
const gatewayClientEnv = "OA_TEST_GATEWAY_CLIENT"

const gatewayChatBody = `{"model":"fixture-chat:1b","messages":[{"role":"user","content":"hi"}],"stream":false}`

func gatewayClientMain(address string) int {
	client := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil}}
	response, err := client.Post("http://"+address+"/api/chat", "application/json", strings.NewReader(gatewayChatBody))
	if err != nil {
		fmt.Printf("0\n%v", err)
		return 0
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		fmt.Printf("0\n%v", err)
		return 0
	}
	fmt.Printf("%d\n%s", response.StatusCode, raw)
	return 0
}

// lowIntegrityPrimaryToken is this account's token lowered to low integrity,
// outside any AppContainer. Lowering a duplicate of one's own token needs no
// privilege, no helper and no elevation.
func lowIntegrityPrimaryToken(t *testing.T) windows.Token {
	t.Helper()
	var cur windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &cur); err != nil {
		t.Fatalf("OpenProcessToken: %v", err)
	}
	defer cur.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(cur, 0, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		t.Fatalf("DuplicateTokenEx: %v", err)
	}
	t.Cleanup(func() { dup.Close() })
	low, err := windows.StringToSid("S-1-16-4096")
	if err != nil {
		t.Fatal(err)
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: low, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(dup, windows.TokenIntegrityLevel,
		(*byte)(unsafe.Pointer(&label)), uint32(unsafe.Sizeof(label))+windows.GetLengthSid(low)); err != nil {
		t.Fatalf("SetTokenInformation(TokenIntegrityLevel): %v", err)
	}
	return dup
}

// gatewayClientCall runs image as an Ollama client of the runtime's gateway,
// under token when it is not zero, and returns the reply's status and body.
func gatewayClientCall(t *testing.T, image string, options runtimeFlags, token windows.Token) (int, string) {
	t.Helper()
	cmd := exec.Command(image, "-test.run=^$")
	cmd.Env = append(os.Environ(), gatewayClientEnv+"="+options.gateway)
	cmd.Stderr = os.Stderr
	if token != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
	}
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("gateway client: %v\n%s", err, raw)
	}
	status, body, _ := strings.Cut(string(raw), "\n")
	code, err := strconv.Atoi(status)
	if err != nil {
		t.Fatalf("gateway client printed %q", raw)
	}
	return code, body
}

// Architect ruling 40 (2026-11-24), point 3: a low-integrity copy of a
// program the person allowed to use a model is refused low_integrity by the
// runtime's gateway, through the production binding, while the same image at
// medium integrity completes. The copy runs under a restricted token this
// test lowers itself; no SYSTEM helper and no UAC.
func TestGatewayRefusesALowIntegrityCopyOfAnAllowedProgram(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("gateway requires native Program and loopback proof")
	}
	wait := gatewayQuestionWait
	gatewayQuestionWait = 200 * time.Millisecond
	t.Cleanup(func() { gatewayQuestionWait = wait })
	engine := startGatewayEngine(t)
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	image := copyTestBinary(t, "gateway-ollama-client")
	setCompleteRule(t, options.endpoint, image, "lmstudio", true)

	if status, body := gatewayClientCall(t, image, options, 0); status != http.StatusOK || !strings.Contains(body, "Hello through the runtime") {
		t.Fatalf("the allowed program at medium integrity: %d %s", status, body)
	}
	chats := engine.chats(t)
	status, body := gatewayClientCall(t, image, options, lowIntegrityPrimaryToken(t))
	if status != http.StatusForbidden || !strings.Contains(body, "(low_integrity)") {
		t.Fatalf("the low-integrity copy: %d %s", status, body)
	}
	if engine.chats(t) != chats {
		t.Fatal("the low-integrity copy reached the engine")
	}
	if pending := pendingFirstUse(t, options); len(pending) != 0 {
		t.Fatalf("the low-integrity copy raised questions: %+v", pending)
	}
}
