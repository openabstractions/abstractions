package plugtest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"
)

// RuntimeVariable names the environment variable RunContract sets for a
// plug test binary: JSON {"runtime_program", "endpoint"}.
const RuntimeVariable = "OA_PLUGTEST_RUNTIME"

// PersonVariable names the fixture home the plug test binary runs in.
// USERPROFILE or HOME, APPDATA and LOCALAPPDATA must point into it.
const PersonVariable = "OA_TEST_PERSON"

// Main is a plug test binary's entry. The author's TestMain calls it first:
//
//	func TestMain(m *testing.M) {
//		if code, ok := plugtest.Main(host, application, panel); ok {
//			os.Exit(code)
//		}
//		os.Exit(m.Run())
//	}
//
// It returns ok false when RuntimeVariable is unset. Otherwise it runs
// plug.Main against the runtime the variable names, verified by its program
// path, with its documents as ContractDocuments rewrites them, and returns
// the exit code. It refuses a relative runtime_program and
// a process whose home folders lie outside PersonVariable's fixture home.
// A missing endpoint means ABSTRACTION_RUNTIME_ENDPOINT.
func Main(host plug.Host, application, panel []byte) (code int, ok bool) {
	raw := os.Getenv(RuntimeVariable)
	if raw == "" {
		return 0, false
	}
	var cfg struct {
		RuntimeProgram string `json:"runtime_program"`
		Endpoint       string `json:"endpoint"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil || !filepath.IsAbs(cfg.RuntimeProgram) {
		fmt.Fprintln(os.Stderr, "plugtest: "+RuntimeVariable+" needs an absolute runtime_program")
		return 2, true
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = os.Getenv("ABSTRACTION_RUNTIME_ENDPOINT")
	}
	if cfg.Endpoint == "" {
		fmt.Fprintln(os.Stderr, "plugtest: no runtime endpoint")
		return 2, true
	}
	person := os.Getenv(PersonVariable)
	if person == "" || !samePath(firstSet(os.Getenv("USERPROFILE"), os.Getenv("HOME")), person) ||
		!within(os.Getenv("APPDATA"), person) || !within(os.Getenv("LOCALAPPDATA"), person) {
		fmt.Fprintln(os.Stderr, "plugtest: refused; "+PersonVariable+" must name a fixture home that USERPROFILE or HOME, APPDATA and LOCALAPPDATA point into")
		return 2, true
	}
	who, err := identity.Self()
	if err != nil {
		fmt.Fprintln(os.Stderr, "plugtest:", err)
		return 1, true
	}
	expected := listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(filepath.Clean(cfg.RuntimeProgram))}
	endpoint := cfg.Endpoint
	plugruntime.Machine = func() *facade.Machine { return facade.NewVerified(endpoint, expected) }
	application, panel, err = ContractDocuments(application, panel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "plugtest:", err)
		return 2, true
	}
	return plug.Main(host, application, panel), true
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func samePath(a, b string) bool {
	return a != "" && identity.SamePathName(filepath.Clean(a), filepath.Clean(b))
}

// within reports whether path lies inside root; an unset variable counts,
// as on a platform without it.
func within(path, root string) bool {
	if path == "" {
		return true
	}
	path, root = filepath.Clean(path), filepath.Clean(root)
	return identity.SamePathName(path, root) || identity.PathNameWithin(path, root)
}
