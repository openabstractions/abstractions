package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	refusalSelection = "RefusalSource,RefusalDecision,RefusalAsk,RefusalDetail"
	refusalPackage   = "github.com/openabstractions/abstraction-rights/go/abstraction/rights/refusal"
)

func refusalLeafFixture(t *testing.T) (root, rights, loan string) {
	t.Helper()
	root = t.TempDir()
	rights = "openabstractions-flat/abstraction-rights"
	loan = "openabstractions-flat/abstraction-storage"
	for _, name := range []string{"abstraction-rights/rights.thrift", "abstraction-storage/loan.thrift"} {
		data, err := os.ReadFile(productionFile(t, name))
		if err != nil {
			t.Fatal(err)
		}
		writeNamespaceFile(t, root, "openabstractions-flat/"+name, string(data))
	}
	writeNamespaceFile(t, root, "go.work", "go 1.26.0\n")
	writeNamespaceFile(t, root, "openabstractions-flat/go.mod", "module github.com/openabstractions\ngo 1.26.0\n")
	writeNamespaceFile(t, root, "scripts/generate.targets",
		rights+"/rights.thrift "+rights+" go --named-codecs -only="+refusalSelection+" --namespace=go=abstraction.rights.refusal\n"+
			rights+"/rights.thrift "+rights+" go --named-codecs --go-alias="+refusalSelection+"="+refusalPackage+"\n")
	return root, filepath.Join(root, rights), filepath.Join(root, loan)
}

func TestGoRefusalLeafRoundTrip(t *testing.T) {
	root, rights, loan := refusalLeafFixture(t)
	for _, args := range [][]string{
		{filepath.Join(rights, "rights.thrift"), rights, "go", "--named-codecs", "-only=" + refusalSelection, "--namespace=go=abstraction.rights.refusal"},
		{filepath.Join(rights, "rights.thrift"), rights, "go", "--named-codecs", "--go-alias=" + refusalSelection + "=" + refusalPackage},
		{filepath.Join(loan, "loan.thrift"), loan, "go", "--go-import=rights=" + refusalPackage},
	} {
		if err := run(args, &bytes.Buffer{}); err != nil {
			t.Fatal(args, err)
		}
	}
	writeNamespaceFile(t, root, "openabstractions-flat/refusal_leaf_test.go", refusalLeafWitness)
	cmd := exec.Command("go", "test", ".")
	cmd.Dir = filepath.Join(root, "openabstractions-flat")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly", "GOPROXY=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated Rights and loan round trip: %v\n%s", err, output)
	}
}

func TestGoMappedRefusalLeafRejectsUnselectedType(t *testing.T) {
	root, _, loan := refusalLeafFixture(t)
	path := filepath.Join(loan, "loan.thrift")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	field := " 4: optional rights.RefusalDetail refusal(omit=\"absent\")"
	extra := "\n 5: optional rights.Subject subject(omit=\"absent\")"
	if !bytes.Contains(data, []byte(field)) {
		t.Fatal("BorrowResult fixture no longer has the refusal field")
	}
	writeNamespaceFile(t, loan, "loan.thrift", strings.Replace(string(data), field, field+extra, 1))
	out := filepath.Join(root, "new")
	err = run([]string{path, out, "go", "--go-import=rights=" + refusalPackage}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "does not declare Subject") {
		t.Fatalf("expected the leaf mapping to refuse Subject: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("invalid mapping wrote an output: %v", err)
	}
}

const refusalLeafWitness = `package refusal_fixture

import (
	"bytes"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/abstraction/rights/refusal"
	"github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

func TestRefusalIdentityWireAndOffset(t *testing.T) {
	var detail api.RefusalDetail = refusal.RefusalDetail{
		Source: api.RefusalSourceRights, Decision: api.RefusalDecisionNotGranted,
		Ask: api.RefusalAskNone, Action: "abstraction.storage/loan.borrow",
	}
	if decision, ok := api.ParseRefusalDecision("not_granted"); !ok || decision != refusal.RefusalDecisionNotGranted {
		t.Fatal("closed enum helpers lost type identity")
	}
	if got := api.RefusalAskValues(); len(got) != 2 || got[1] != refusal.RefusalAskNone {
		t.Fatal("enum values differ", got)
	}
	standalone := refusal.EncodeRefusalDetail(&detail)
	want := "{\n  \"source\": \"rights\",\n  \"decision\": \"not_granted\",\n  \"ask\": \"none\",\n  \"action\": \"abstraction.storage/loan.borrow\"\n}\n"
	if string(standalone) != want {
		t.Fatalf("canonical refusal bytes changed: %q", standalone)
	}
	if got := api.EncodeRefusalDetail(&detail); !bytes.Equal(got, standalone) {
		t.Fatalf("API and leaf bytes differ: %q and %q", got, standalone)
	}
	if got, err := api.DecodeRefusalDetail(standalone); err != nil || *got != detail {
		t.Fatalf("API did not decode leaf bytes: %v %v", got, err)
	}
	loanWire := loan.EncodeBorrowResult(&loan.BorrowResult{Outcome: loan.BorrowOutcomeUnavailable, Refusal: &detail})
	nested := refusal.EncodeRefusalDetailAt(&detail, 1)
	if !bytes.Contains(loanWire, append([]byte("\"refusal\": "), nested...)) {
		t.Fatalf("loan's nested refusal differs from the leaf: %q", loanWire)
	}
	got, err := loan.DecodeBorrowResult(loanWire)
	if err != nil || got.Refusal == nil || *got.Refusal != detail {
		t.Fatalf("loan did not decode the same refusal: %v %v", got, err)
	}
	var throughAPI *api.RefusalDetail = got.Refusal
	if got := api.EncodeRefusalDetail(throughAPI); !bytes.Equal(got, standalone) {
		t.Fatalf("loan-to-API encoding changed the bytes: %q", got)
	}

	bad := detail
	bad.Action = string([]byte{0xff})
	raw := bytes.Replace(bytes.TrimSuffix(standalone, []byte{'\n'}), []byte(detail.Action), []byte(bad.Action), 1)
	for _, value := range []any{bad, &bad} {
		if got, err := api.ToJSON(value); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("generic ToJSON did not preserve the old bytes: %q, %v", got, err)
		}
	}
	t.Run("named encoder validates text", func(t *testing.T) {
		defer func() {
			if p, ok := recover().(*api.Refusal); !ok || p.Word != "bad_string" {
				t.Fatalf("named encoder did not refuse malformed UTF-8: %v", p)
			}
		}()
		api.EncodeRefusalDetail(&bad)
	})

	invalid := []byte("{\"source\":\"rights\",\"decision\":\"bogus\",\"ask\":\"none\"}")
	wantOffset := len("{\"source\":\"rights\",\"decision\":\"bogus\"")
	_, leafRead, leafErr := refusal.DecodeRefusalDetailAt(invalid, 0, 64)
	_, apiRead, apiErr := api.DecodeRefusalDetailAt(invalid, 0, 64)
	leafRefusal, leafOK := leafErr.(*refusal.Refusal)
	apiRefusal, apiOK := apiErr.(*api.Refusal)
	if !leafOK || !apiOK || leafRefusal.Word != "bad_enum" || apiRefusal.Word != leafRefusal.Word ||
		leafRead != wantOffset || apiRead != leafRead ||
		leafRefusal.Offset != wantOffset || apiRefusal.Offset != leafRefusal.Offset {
		t.Fatalf("refusal or byte position changed: leaf (%d, %v), API (%d, %v)", leafRead, leafErr, apiRead, apiErr)
	}
	var named *api.Refusal
	if !errors.As(apiErr, &named) || named.Word != "bad_enum" || named.Offset != wantOffset {
		t.Fatalf("named codec error cannot be recognized as API refusal: %v", apiErr)
	}
	_, methodErr := api.RefusalDecision(0).MarshalJSON()
	var method *refusal.Refusal
	if !errors.As(methodErr, &method) || method.Word != "bad_enum" || errors.As(methodErr, &named) {
		t.Fatalf("direct enum method error must be recognized as leaf refusal: %v", methodErr)
	}
	prefix := []byte("{\"outcome\":\"unavailable\",\"detail\":\"\",\"refusal\":")
	_, err = loan.DecodeBorrowResult(append(append(prefix, invalid...), '}'))
	if nestedRefusal, ok := err.(*loan.Refusal); !ok || nestedRefusal.Word != "bad_enum" || nestedRefusal.Offset != len(prefix)+wantOffset {
		t.Fatalf("loan decoder did not rebase the refusal: %v", err)
	}

	defer func() {
		if p, ok := recover().(*api.Refusal); !ok || p.Word != "depth_exceeded" || p.Offset != 0 {
			t.Fatalf("API encoder did not translate the leaf refusal: %v", p)
		}
	}()
	api.EncodeRefusalDetailAt(&detail, 64)
}
`
