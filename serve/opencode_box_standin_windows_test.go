//go:build windows

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// The OpenCode stand-in is this test binary copied as opencode.exe and
// started by OA's OpenCode launcher in its box. The box passes it only its
// own environment, so it reads what to do from openCodeStandInOrders in the
// workspace and writes what it saw to openCodeStandInResult there.
const (
	openCodeStandInOrders = "oc-standin-orders.json"
	openCodeStandInResult = "oc-standin-result.json"
)

func init() {
	if os.Getenv("OPENCODE_CONFIG") != "" && strings.EqualFold(filepath.Base(os.Args[0]), "opencode.exe") {
		os.Exit(openCodeStandIn())
	}
}

// openCodeStandInOrders is what the test asks the stand-in to do.
type openCodeOrders struct {
	// Read names files outside the box's grants the stand-in reads.
	Read []string
	// Second is a folder the stand-in writes in without asking for it, when
	// WriteSecond is set.
	Second string
	// WriteSecond writes in Second.
	WriteSecond bool
	// Messages, when set, has the stand-in message Claude through the
	// runtime's box-chats@1 leaf as the plugin does and wait for an
	// answer (openCodeStandInMessages).
	Messages *openCodeMessageOrders
	// AskFolders are folders the stand-in asks for itself, one after the
	// other, with the Asks question box.folder.change, writing in each the
	// answer allows.
	AskFolders []string
	// AskOtherBox is another box's subject the stand-in names in one
	// box.folder.change question.
	AskOtherBox string
}

// openCodeFolderSeen is what the stand-in read of one folder it asked for.
type openCodeFolderSeen struct {
	Outcome, Option, Wrote string
}

// openCodeSeen is what the stand-in saw inside its box.
type openCodeSeen struct {
	Container, Box string
	AskID, Ask     string
	WroteWorkspace string
	Reads          map[string]string
	WroteSecond    string
	Messages       openCodeMessagesSeen
	Folders        []openCodeFolderSeen
	OtherBox       string
	Errors         []string
}

func openCodeStandIn() int {
	var seen openCodeSeen
	fail := func(what string, err error) { seen.Errors = append(seen.Errors, what+": "+err.Error()) }
	outcome := func(err error) string {
		if err == nil {
			return "ok"
		}
		return "refused: " + err.Error()
	}
	defer func() {
		data, _ := json.Marshal(seen)
		//unchecked: the test reads no result and fails
		os.WriteFile(openCodeStandInResult, data, 0o600)
	}()
	var orders openCodeOrders
	if raw, err := os.ReadFile(openCodeStandInOrders); err != nil || json.Unmarshal(raw, &orders) != nil {
		fail("orders", errors.Join(errors.New("unreadable"), err))
		return 0
	}
	// Its identity as the kernel proves it.
	if self, err := identity.Self(); err != nil {
		fail("self", err)
	} else {
		seen.Container, seen.Box = self.Container.ID, self.Container.Box
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// Its identity as the runtime sees it: the asker of one question, which
	// the test reads back through the operator. The runtime endpoint is the
	// one the launcher wrote into the generated config.
	var config struct {
		Provider map[string]struct {
			Options struct {
				RuntimeEndpoint string `json:"runtimeEndpoint"`
			} `json:"options"`
		} `json:"provider"`
	}
	if raw, err := os.ReadFile(os.Getenv("OPENCODE_CONFIG")); err != nil || json.Unmarshal(raw, &config) != nil {
		fail("config", errors.Join(errors.New("unreadable"), err))
	} else if app, err := client.New(config.Provider["oa"].Options.RuntimeEndpoint).ResolveAsksApplication(ctx, local); err != nil {
		fail("resolve asks", err)
	} else if asked, err := app.AskContext(ctx, asksapi.ApplicationQuestion{RequestKey: "oc-standin", Key: "download.reach", Slots: map[string]string{"host": "example.com"}}); err != nil {
		fail("ask", err)
	} else {
		seen.Ask = asked.Outcome.String()
		if asked.Answer != nil {
			seen.AskID = asked.Answer.ID
		}
		openCodeStandInFolders(ctx, app, orders, &seen)
	}
	if orders.Messages != nil {
		openCodeStandInMessages(ctx, &seen, *orders.Messages)
	}
	seen.WroteWorkspace = outcome(os.WriteFile("written-in-box.txt", []byte("boxed"), 0o600))
	seen.Reads = map[string]string{}
	for _, path := range orders.Read {
		_, err := os.ReadFile(path)
		seen.Reads[path] = outcome(err)
	}
	if orders.WriteSecond {
		seen.WroteSecond = outcome(os.WriteFile(filepath.Join(orders.Second, "after-remove.txt"), []byte("boxed"), 0o600))
	}
	return 0
}

// openCodeStandInFolders asks for each ordered folder as the plugin does:
// box.folder.change with the folder alone, held on Observe until answered.
func openCodeStandInFolders(ctx context.Context, app *askclient.Client, orders openCodeOrders, seen *openCodeSeen) {
	if orders.AskOtherBox != "" {
		asked, err := app.AskContext(ctx, asksapi.ApplicationQuestion{RequestKey: "other-box", Key: asks.BoxFolderChangeKey,
			Slots: map[string]string{"box": orders.AskOtherBox, "folder": orders.AskFolders[0]}})
		seen.OtherBox = asked.Outcome.String()
		if err != nil {
			seen.OtherBox = "error: " + err.Error()
		}
	}
	for i, folder := range orders.AskFolders {
		var got openCodeFolderSeen
		key := fmt.Sprintf("folder-%d", i)
		observed, err := app.AskContext(ctx, asksapi.ApplicationQuestion{RequestKey: key, Key: asks.BoxFolderChangeKey, Slots: map[string]string{"folder": folder}})
		for err == nil && observed.Outcome == askclient.ObservationOutcomePending && ctx.Err() == nil {
			observed, err = app.ObserveContext(ctx, key, 25000)
		}
		if err != nil {
			got.Outcome = "error: " + err.Error()
		} else {
			got.Outcome = observed.Outcome.String()
			if observed.Answer != nil {
				got.Option = observed.Answer.Option
			}
		}
		if got.Outcome == "answered" && got.Option == "allow" {
			err := os.WriteFile(filepath.Join(folder, "granted.txt"), []byte("boxed"), 0o600)
			got.Wrote = "ok"
			if err != nil {
				got.Wrote = "refused: " + err.Error()
			}
		} else if err := os.WriteFile(filepath.Join(folder, "not-granted.txt"), []byte("boxed"), 0o600); err == nil {
			got.Wrote = "ok"
		}
		seen.Folders = append(seen.Folders, got)
	}
}

// openCodeGuestData is the guest data the OpenCode installer's launcher
// writes with official-install.js from the plugin and config. It runs on the
// test's own goroutine, where a skip or a failure ends the test.
func openCodeGuestData(t *testing.T, plugin, config string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: ", err)
	}
	install, err := filepath.Abs(privateInput(t, "..", "adopters", "opencode", "official-install.js"))
	if err != nil {
		t.Fatal(err)
	}
	script := `import {guestData, writeGuest} from ` + strconv.Quote(fileURL(install)) + `;
const [plugin, config, out] = process.argv.slice(1);
process.stdout.write(writeGuest(out, guestData({plugin, config})));`
	out, err := exec.Command(node, "--input-type=module", "-e", script, plugin, config, t.TempDir()).Output()
	if err != nil {
		t.Fatalf("official-install.js guest data: %v", err)
	}
	return string(out)
}

// openCodeBoxOpen runs `box open opencode` in the workspace with the guest
// data, as the OpenCode installer's launcher does.
func openCodeBoxOpen(options runtimeFlags, runtimeProgram, ws, program, plugin, guest string, stdout, diag io.Writer) error {
	return boxOpenCommand([]string{"opencode", "--workspace", ws, "--program", program, "--read-execute", plugin, "--guest", guest,
		"--state-dir", options.stateDir, "--endpoint", options.endpoint, "--runtime-program", runtimeProgram, "--", ws}, stdout, diag)
}

// TestOpenCodeRunsInItsWorkspaceBoxAndGetsASecondFolderLive is stage 2's
// acceptance on the real runtime start, registry and schema: OA's OpenCode
// launch retires the fixed profile of earlier releases and restores the
// access list it set; OpenCode runs in box:opencode/<workspace>, which the
// kernel and the runtime report; it changes the workspace with no question
// and reads neither another project nor a key folder; the plugin's request
// for a second folder raises one box.folder.change question, and after the
// person's Allow the same process writes there with no restart. At exit
// every access list is restored, the folder stays kept, and after 'box
// remove' the next launch cannot write there (box admission ruling §1,
// acceptance 1, 3, 4 and 5).
