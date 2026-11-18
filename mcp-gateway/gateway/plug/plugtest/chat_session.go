package plugtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ChatSession starts program, a plug test binary whose TestMain calls Main,
// as one chat's MCP server, as the agent program starts it, and returns the
// agent program's session with it, closed when the test ends. The plug keeps
// its own names and documents, runs in a fixture home of its own, and its
// runtime is an endpoint nothing serves. env is added to the plug's
// environment.
func ChatSession(t *testing.T, program string, env ...string) *mcp.ClientSession {
	t.Helper()
	person := t.TempDir()
	home, err := fixtureHomeEnv(person, map[string]string{"runtime_program": filepath.Join(person, "openabstractions"+programSuffix), "endpoint": absentEndpoint(person)})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program)
	cmd.Dir = person
	cmd.Env = append(append(environWithoutEndpoint(), home...), OwnNamesVariable+"=1")
	cmd.Env = append(cmd.Env, env...)
	logged := filepath.Join(person, "plug.stderr.log")
	stderr, err := os.Create(logged)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr
	if err := endWithThisProcess(cmd); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "plugtest", Version: "chat-session"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		raw, _ := os.ReadFile(logged)
		t.Fatalf("start %s as a chat's MCP server: %v\n%s", program, err, raw)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// ToolNames are the names a tools/list of session lists.
func ToolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// ShippedNameCopy is a copy of this test binary under name, a helper's
// shipped program name, with this system's program suffix.
func ShippedNameCopy(t *testing.T, name string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), name+programSuffix)
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	return program
}
