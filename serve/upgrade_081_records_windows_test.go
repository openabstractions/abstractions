package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// upgrade081State holds the applications records a signed 0.8.1 runtime
// wrote in the Sandbox upgrade check (release/sandbox_apps.ps1): OpenCode with
// OA's descriptor and pin, and the installation's two signed program records.
// The program records keep each image's identity.Code in its 0.8.1 layout,
// before the publisher subject fields of 2026-11-23.
const upgrade081State = "testdata/upgrade-0.8.1-state"

// The 0.9.0 upgrade check on 2026-11-28: the runtime that started after the
// upgrade refused the 0.8.1 program records as an invalid payload, served no
// applications@3, and the Panel read every app connection as incompatible.
// The shipped runtime started on those records serves applications@3, and a
// client resolves it and reads through it.
func TestTheRuntimeServesApplicationsV3OnRecordsA081RuntimeWrote(t *testing.T) {
	composed := make(chan *applicationsHost, 1)
	var state string
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {
		if stateDir == state {
			composed <- h
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		state = o.stateDir
		copyUpgradeState(t, upgrade081State, o.stateDir)
		savePriorRegistryPolicy(t, state, installationRule{ActionApplicationManage, "account"})
	})
	var h *applicationsHost
	select {
	case h = <-composed:
	default:
		t.Fatal("the runtime composed no applications host")
	}
	if h.v3 == nil {
		t.Fatal("the runtime left applications@3 unserved on 0.8.1 records")
	}
	gateway, err := applicationsV3Client(t.Context(), client.NewVerified(options.endpoint, runtimeExpectation(t)))
	if err != nil {
		t.Fatalf("resolve applications@3 as the Panel does: %v", err)
	}
	enrollment, err := gateway.ReadAgentEnrollment("oa-opencode-integration")
	if err != nil || enrollment.Outcome == applications.OutcomeUnavailable {
		t.Fatalf("read the OpenCode connection through applications@3: %+v %v", enrollment, err)
	}
	page, err := gateway.Observe(applications.Query{Limit: 64})
	if err != nil || page.Outcome == applications.OutcomeUnavailable {
		t.Fatalf("list applications through applications@3: %+v %v", page, err)
	}
	t.Logf("enrollment %s, observe %s", enrollment.Outcome, page.Outcome)
}

// copyUpgradeState writes every file under from into the runtime state
// folder to before the runtime starts.
func copyUpgradeState(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An earlier Code layout gains the missing fields at their zero values in
// field order; an object of another shape keeps its bytes.
func TestRetainedCodeMembersCompleteAnEarlierLayout(t *testing.T) {
	older := []byte(`{"image":{"code":{"Subject":"S","Issuer":"I","Trusted":true,"Status":"valid","Catalog":false,"TeamID":"","SharedInterpreter":false,"RunsForeignCode":false,"ForeignCode":""},"proof":6}}`)
	got, ok := retainedCodeMembers(older)
	want := `{"image":{"code":{"Subject":"S","Issuer":"I","Trusted":true,"Status":"valid","Catalog":false,"Description":"","OriginalName":"","Organization":"","CommonName":"","Country":"","SerialNumber":"","Jurisdiction":"","State":"","Locality":"","Product":"","TeamAnchored":false,"DevKeyID":"","DevPublisher":"","DevMachine":false,"TeamID":"","SharedInterpreter":false,"RunsForeignCode":false,"ForeignCode":""},"proof":6}}`
	if !ok || string(got) != want {
		t.Fatalf("completed:\n%s\nwant:\n%s", got, want)
	}
	var today struct {
		Image struct {
			Code  identity.Code `json:"code"`
			Proof int           `json:"proof"`
		} `json:"image"`
	}
	d := json.NewDecoder(bytes.NewReader(got))
	d.DisallowUnknownFields()
	if err := d.Decode(&today); err != nil {
		t.Fatalf("today's reader refused the completed layout: %v", err)
	}
	if again, err := json.Marshal(today.Image.Code); err != nil || !strings.Contains(string(got), string(again)) {
		t.Fatalf("today's Code writes %s, not the completed layout %s (%v)", again, got, err)
	}
	for _, raw := range []string{
		`{"code":{"Subject":"S","Status":"valid","Issuer":"I","Trusted":true}}`,
		`{"code":{"Subject":"S","Issuer":"I","Trusted":true,"Status":"valid","Unknown":""}}`,
		`{"code":{"Subject":"S","Issuer":"I","Trusted":true,"Status":"valid","Status":"x"}}`,
		want,
	} {
		if out, ok := retainedCodeMembers([]byte(raw)); ok || string(out) != raw {
			t.Fatalf("%s changed to %s", raw, out)
		}
	}
}
