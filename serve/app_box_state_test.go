package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// boxStateOperator is the person's door on a started runtime, called by this
// test binary: one of the runtime's operator programs.
func boxStateOperator(t *testing.T, ctx context.Context, endpoint string) *applications.ApplicationsOperatorClient {
	t.Helper()
	binding, err := client.NewVerified(endpoint, runtimeExpectation(t)).ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		t.Fatal(err)
	}
	return applications.NewApplicationsOperatorClient(binding.Transport().WithContext(ctx))
}

// TestAppBoxStateFollowsDeclarationThenPerson runs the real runtime and
// pins the owner's decision of 2026-11-23 (ruling
// RULING-2026-11-23-box-by-declaration.md): an adopter with a box declared
// reads boxed, here through this unsigned runtime's compiled preview entry
// (proofs-and-sources 4.1); a third-party app reads unboxed until the
// person's own action boxes it; the person also takes the adopter out of its
// box. OA's launcher reads the same choice from the runtime state folder.
func TestAppBoxStateFollowsDeclarationThenPerson(t *testing.T) {
	options, _ := isolatedRuntime(t)
	startGroupRuntime(t, options)
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	operator := boxStateOperator(t, ctx, options.endpoint)

	want := func(app string, boxed bool, source applications.BoxSource) {
		t.Helper()
		got, err := operator.ReadBox(app)
		if err != nil || got.Outcome != applications.OutcomePage || got.Application != app || got.Boxed != boxed || got.Source != source {
			t.Fatalf("ReadBox(%s) = %+v, %v; want boxed %v from %s", app, got, err, boxed, source)
		}
		choice, err := appBoxSelection(ctx, options.stateDir, app)
		if err != nil || source == applications.BoxSourcePerson && (choice.source != source || choice.boxed != boxed) ||
			source != applications.BoxSourcePerson && choice.source != applications.BoxSourceNone {
			t.Fatalf("appBoxSelection(%s) = %+v, %v; want boxed %v from %s", app, choice, err, boxed, source)
		}
	}

	if _, preview := previewBoxes["opencode"]; preview {
		want("opencode", true, applications.BoxSourceDeclaration)
	} else {
		want("opencode", false, applications.BoxSourceNone)
	}
	want("thirdparty", false, applications.BoxSourceNone)

	// The person's own command, through the same door.
	var out, diag bytes.Buffer
	if err := boxCommand([]string{"app", "thirdparty", "on", "--endpoint", options.endpoint}, &out, &diag); err != nil {
		t.Fatalf("box app thirdparty on: %v\n%s", err, diag.String())
	}
	if got := out.String(); got != "thirdparty starts in its box from its next start.\n" {
		t.Fatalf("box app on printed %q", got)
	}
	want("thirdparty", true, applications.BoxSourcePerson)
	out.Reset()
	if err := boxCommand([]string{"app", "thirdparty", "--endpoint", options.endpoint}, &out, &diag); err != nil || out.String() != "thirdparty starts in its box. You set this.\n" {
		t.Fatalf("box app thirdparty: %q %v\n%s", out.String(), err, diag.String())
	}

	// Taking the adopter out of its box is the person's action too.
	if got, err := operator.SetBox("opencode", false); err != nil || got.Outcome != applications.OutcomeApplied || got.Boxed || got.Source != applications.BoxSourcePerson {
		t.Fatalf("SetBox(opencode, false) = %+v, %v", got, err)
	}
	want("opencode", false, applications.BoxSourcePerson)
	want("thirdparty", true, applications.BoxSourcePerson)

	if got, err := operator.SetBox("Not-A-Name", true); err != nil || got.Outcome != applications.OutcomeInvalid {
		t.Fatalf("SetBox of a bad name = %+v, %v", got, err)
	}
}

// TestSetBoxRepairsItsRecord: a record the runtime cannot decode is OA's
// own and is replaced by the person's next choice.
func TestSetBoxRepairsItsRecord(t *testing.T) {
	d, reported := boxStateDirectory(t)
	if err := os.WriteFile(filepath.Join(d.dir, appBoxFile), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, preview := previewBoxes["opencode"]
	if got := d.readBox(context.Background(), "opencode"); got.Outcome != applications.OutcomePage || got.Boxed != preview ||
		preview && got.Source != applications.BoxSourceDeclaration {
		t.Fatalf("readBox over an unreadable record = %+v", got)
	}
	if got := d.setBox(context.Background(), "thirdparty", true); got.Outcome != applications.OutcomeApplied || !got.Boxed {
		t.Fatalf("setBox over an unreadable record = %+v", got)
	}
	if len(*reported) < 2 || !strings.Contains((*reported)[len(*reported)-1].Error(), "replacing") {
		t.Fatalf("reports %v", *reported)
	}
	if choice, err := appBoxSelection(context.Background(), filepath.Dir(d.dir), "thirdparty"); err != nil || !choice.boxed || choice.source != applications.BoxSourcePerson {
		t.Fatalf("after repair appBoxSelection = %+v, %v", choice, err)
	}
}

// TestBoxDoorRefusesWithoutProof: the operator door without a transport
// proof of the caller refuses both verbs and records nothing.
func TestBoxDoorRefusesWithoutProof(t *testing.T) {
	d, _ := boxStateDirectory(t)
	d.operator = func(string) bool { return true }
	door := applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: &applicationsOperatorReceiver{host: &applicationsHost{directory: d}, ctx: context.Background()}})
	if got, err := door.SetBox("thirdparty", true); err != nil || got.Outcome != applications.OutcomeForbidden {
		t.Fatalf("SetBox without proof = %+v, %v", got, err)
	}
	if got, err := door.ReadBox("thirdparty"); err != nil || got.Outcome != applications.OutcomeForbidden {
		t.Fatalf("ReadBox without proof = %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(d.dir, appBoxFile)); !os.IsNotExist(err) {
		t.Fatalf("a refused SetBox wrote the record: %v", err)
	}
}

func boxStateDirectory(t *testing.T) (*applicationDirectory, *[]error) {
	t.Helper()
	d, err := openApplications(t.TempDir(), "account", func(context.Context, rwire.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	reported := &[]error{}
	d.connectReport = func(err error) { *reported = append(*reported, err) }
	return d, reported
}
