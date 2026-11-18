package wrappedengine

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
)

// TestMain keeps the tests and the programs they start away from the
// person's own per-user folders.
func TestMain(m *testing.M) { os.Exit(personfolders.Main(m)) }

// left is the time the test has left, or a minute without a deadline.
func left(t *testing.T) time.Duration {
	if end, ok := t.Deadline(); ok {
		return time.Until(end)
	}
	return time.Minute
}

// startBridge starts the built bridge as the provider does, on an inherited
// endpoint, and returns a client of its embed@1 and the bridge's process ID.
func startBridge(t *testing.T) (*api.EmbedderClient, int) {
	t.Helper()
	build := os.Getenv("WRAPPED_ENGINE_BUILD")
	if build == "" || runtime.GOOS != "windows" {
		t.Skip("set WRAPPED_ENGINE_BUILD to the folder build.bat wrote")
	}
	// The channel's path is short, so its folder has a short name.
	folder, err := os.MkdirTemp("", "we-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(folder) })
	dir, err := enginelaunch.NewSocketDir(filepath.Join(folder, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dir.Remove() })
	endpoint, err := enginelaunch.NewInheritedEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endpoint.Close() })
	var output bytes.Buffer
	process, err := engineproc.Start(engineproc.Spec{Program: filepath.Join(build, "wordprint-bridge.exe"),
		Args:    []string{"--endpoint", endpoint.Argument()},
		Env:     append([]string{"SystemRoot=" + os.Getenv("SystemRoot")}, endpoint.Environment()...),
		Inherit: endpoint.Inherit(), Output: &output})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { process.Stop(left(t)); t.Log(output.String()) })
	if err := endpoint.Handed(); err != nil {
		t.Fatal(err)
	}
	return api.NewEmbedderClient(enginelaunch.EndpointClient(endpoint.Socket, process.Contains(), left(t), 0)), process.PID()
}

func embed(t *testing.T, client *api.EmbedderClient, dimensions int64, texts ...string) api.Embeddings {
	t.Helper()
	reply, err := client.Embed(api.EmbedRequest{Model: "wordprint-en", Inputs: texts, Dimensions: dimensions})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func vector(t *testing.T, text string) []float32 {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	v := make([]float32, len(data)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return v
}

func cosine(a, b []float32) (sum float64) {
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// Similar texts get vectors that lie closer than unrelated ones, and the
// same text gets the same vector.
func TestSimilarTextsLieCloser(t *testing.T) {
	client, _ := startBridge(t)
	reply := embed(t, client, 0, "The cat sleeps on the warm sofa.", "A cat was sleeping on a sofa", "Quarterly tax returns are due in April", "")
	if reply.Outcome != api.EmbedOutcomeCompleted || len(reply.Vectors) != 4 || reply.Dimensions != 384 {
		t.Fatalf("the bridge answered %v %q with %d vectors of %d", reply.Outcome, reply.Reason, len(reply.Vectors), reply.Dimensions)
	}
	var v [][]float32
	for _, text := range reply.Vectors {
		v = append(v, vector(t, text))
		if length := cosine(v[len(v)-1], v[len(v)-1]); len(v[0]) != 384 || math.Abs(length-1) > 1e-5 {
			t.Fatalf("a vector of %d numbers has squared length %f", len(v[0]), length)
		}
	}
	if near, far := cosine(v[0], v[1]), cosine(v[0], v[2]); near < far+0.3 {
		t.Fatalf("similar texts have cosine %f, different ones %f", near, far)
	}
	if again := embed(t, client, 384, "The cat sleeps on the warm sofa."); !slices.Equal(again.Vectors, reply.Vectors[:1]) {
		t.Fatal("the same text gave another vector")
	}
}

// A size the program does not make, and a reply too large, end with a reason.
func TestRequestsTheProgramCannotServe(t *testing.T) {
	client, _ := startBridge(t)
	if r := embed(t, client, 100, "a"); r.Outcome != api.EmbedOutcomeUnavailable || r.Reason != "upstream:dimensions" {
		t.Fatalf("100 dimensions: %v %q", r.Outcome, r.Reason)
	}
	if r := embed(t, client, 0, make([]string, 400)...); r.Outcome != api.EmbedOutcomeUnavailable || r.Reason != "upstream:too_large" {
		t.Fatalf("400 texts: %v %q", r.Outcome, r.Reason)
	}
}

// When wordprint.exe ends, one call says so and the next starts it again.
func TestTheBridgeStartsTheProgramAgain(t *testing.T) {
	client, bridge := startBridge(t)
	before := embed(t, client, 0, "again")
	stop := fmt.Sprintf(`Get-CimInstance Win32_Process -Filter "ParentProcessId=%d and Name='wordprint.exe'" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force; $_.ProcessId }`, bridge)
	if out, err := exec.CommandContext(t.Context(), "powershell", "-NoProfile", "-Command", stop).CombinedOutput(); err != nil || len(bytes.TrimSpace(out)) == 0 {
		t.Fatalf("no wordprint.exe under the bridge: %v %s", err, out)
	}
	if r := embed(t, client, 0, "again"); r.Outcome != api.EmbedOutcomeUnavailable || r.Reason != "engine:stopped" {
		t.Fatalf("with wordprint.exe gone: %v %q", r.Outcome, r.Reason)
	}
	if r := embed(t, client, 0, "again"); !slices.Equal(r.Vectors, before.Vectors) {
		t.Fatalf("after the restart: %v %q", r.Outcome, r.Reason)
	}
}
