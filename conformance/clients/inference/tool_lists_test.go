package inferencefixture_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	swire "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// listHost is a runtime stand-in: an in-memory content store and a chat@4
// host that reads every named list back.
type listHost struct {
	swire.ContentReader
	swire.ContentWriter
	iwire.ChatV4
	mu       sync.Mutex
	objects  map[string][]byte
	staging  map[string]*bytes.Buffer
	digests  map[string]string
	uploaded []string
	turns    []int
	listed   map[string]bool
	tools    []int
	parts    []int
	fail     [2]string
	dropped  atomic.Bool
	begun    int
}

// errDropped fails a call whose connection the host then closes without a
// reply.
var errDropped = errors.New("dropped")

// failing names one store call and the word it answers with; a word
// ending ":thrown" fails the call with that service error.
func (h *listHost) failing(call string) (string, error, bool) {
	if h.fail[0] != call {
		return "", nil, false
	}
	if h.fail[1] == ":dropped" {
		h.dropped.Store(true)
		return "", errDropped, true
	}
	word, thrown := strings.CutSuffix(h.fail[1], ":thrown")
	if thrown {
		return "", &swire.ServiceError{Code: swire.ServiceErrorCode(word)}, true
	}
	return word, nil, true
}

func (h *listHost) Missing(digests []string) (swire.MissingResult, error) {
	if word, err, ok := h.failing("Missing"); ok {
		o, _ := swire.ParseMissingOutcome(word)
		return swire.MissingResult{Outcome: o}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	missing := []string{}
	for _, d := range digests {
		if _, ok := h.objects[d]; !ok {
			missing = append(missing, d)
		}
	}
	return swire.MissingResult{Outcome: swire.MissingOutcomeAnswered, Missing: missing}, nil
}

func (h *listHost) Begin(request, digest string, size int64) (swire.BeginResult, error) {
	if word, err, ok := h.failing("Begin"); ok {
		o, _ := swire.ParseBeginOutcome(word)
		return swire.BeginResult{Outcome: o}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.begun++
	handle := "h" + strconv.Itoa(h.begun)
	h.staging[handle], h.digests[handle] = &bytes.Buffer{}, digest
	return swire.BeginResult{Outcome: swire.BeginOutcomeStarted, Upload: &swire.Upload{Handle: handle, Digest: digest, Size: size}}, nil
}

func (h *listHost) Append(handle string, offset int64, data []byte) (swire.AppendResult, error) {
	if word, err, ok := h.failing("Append"); ok {
		if word == "accepted:stalled" {
			return swire.AppendResult{Outcome: swire.AppendOutcomeAccepted, Received: offset}, nil
		}
		o, _ := swire.ParseAppendOutcome(word)
		return swire.AppendResult{Outcome: o}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.staging[handle].Write(data)
	return swire.AppendResult{Outcome: swire.AppendOutcomeAccepted, Received: offset + int64(len(data))}, nil
}

func (h *listHost) Abort(handle string) (swire.AbortResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.staging[handle]; !ok {
		return swire.AbortResult{Outcome: swire.AbortOutcomeGap}, nil
	}
	delete(h.staging, handle)
	return swire.AbortResult{Outcome: swire.AbortOutcomeAborted}, nil
}

func (h *listHost) Commit(handle string) (swire.CommitResult, error) {
	if word, err, ok := h.failing("Commit"); ok {
		o, _ := swire.ParseCommitOutcome(word)
		return swire.CommitResult{Outcome: o}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	data, digest := h.staging[handle].Bytes(), h.digests[handle]
	sum := sha256.Sum256(data)
	if "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return swire.CommitResult{Outcome: swire.CommitOutcomeMismatch}, nil
	}
	h.objects[digest] = data
	delete(h.staging, handle)
	h.uploaded = append(h.uploaded, digest)
	return swire.CommitResult{Outcome: swire.CommitOutcomeCommitted, Stored: &swire.Stored{Digest: digest, Size: int64(len(data)), Evidence: swire.EvidenceHashed}}, nil
}

func (h *listHost) Start(r iwire.RequestV4) (iwire.ChatAdmission, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns = append(h.turns, len(h.uploaded))
	tools, parts := len(r.Content.Tools), 0
	for _, d := range r.Content.ToolLists {
		h.listed[d] = true
		var listed []json.RawMessage
		if err := json.Unmarshal(h.objects[d], &listed); err != nil {
			return iwire.ChatAdmission{Outcome: iwire.ChatStartOutcomeInvalid, Reason: "content:unknown: " + d}, nil
		}
		tools += len(listed)
	}
	for _, d := range r.Content.MessageLists {
		var listed []struct {
			Parts []json.RawMessage `json:"parts"`
		}
		if err := json.Unmarshal(h.objects[d], &listed); err != nil {
			return iwire.ChatAdmission{Outcome: iwire.ChatStartOutcomeInvalid, Reason: "content:unknown: " + d}, nil
		}
		for _, m := range listed {
			parts += len(m.Parts)
		}
	}
	for _, m := range r.Content.Messages {
		parts += len(m.Parts)
	}
	h.tools, h.parts = append(h.tools, tools), append(h.parts, parts)
	return iwire.ChatAdmission{Outcome: iwire.ChatStartOutcomeAccepted}, nil
}

// 3 MiB of tools and one message of 4,096 small parts, the most a message
// holds, from the C++ ChatStore reach a host in full; the second turn
// uploads no tool list. OA_CPP_CHAT_STORE_PROBE names the built
// inference_chat_store_test.
func TestToolsPastOneFrameTravelAsLists(t *testing.T) {
	probe := os.Getenv("OA_CPP_CHAT_STORE_PROBE")
	if probe == "" {
		t.Skip("OA_CPP_CHAT_STORE_PROBE names no C++ chat store probe")
	}
	host := newListHost()
	ctx, endpoint := serveListHost(t, host)
	out, err := exec.CommandContext(ctx, probe, "--tools", endpoint).CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("C++ chat store with 3 MiB of tools: %v", err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.tools) != 2 || host.tools[0] != 300 || host.tools[1] != 300 {
		t.Fatalf("the host received tools %v, want 300 in each of two turns", host.tools)
	}
	if host.parts[0] != 4097 || host.parts[1] != 4098 {
		t.Fatalf("the host received parts %v, want 4097 then 4098", host.parts)
	}
	if len(host.listed) == 0 {
		t.Fatal("the tools travelled without tool lists")
	}
	for _, d := range host.uploaded[host.turns[0]:host.turns[1]] {
		if host.listed[d] {
			t.Fatalf("the second turn uploaded tool list %s again", d)
		}
	}
}

func newListHost() *listHost {
	return &listHost{objects: map[string][]byte{}, staging: map[string]*bytes.Buffer{}, digests: map[string]string{}, listed: map[string]bool{}}
}

// serveListHost serves host's store and chat@4 on a fresh endpoint until the
// test ends.
func serveListHost(t *testing.T, host *listHost) (context.Context, string) {
	t.Helper()
	endpoint := `\\.\pipe\oa-tool-lists-` + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(toolListsSeq.Add(1), 36)
	if runtime.GOOS != "windows" {
		endpoint = filepath.Join(t.TempDir(), "lists.sock")
	}
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	sessions := listen.Sessions(l, listen.SessionOptions{MaxSessions: 16})
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	workers.Go(func() {
		for {
			conn, err := sessions.Accept()
			if err != nil {
				return
			}
			workers.Go(func() {
				defer conn.Close()
				call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
				if err != nil {
					return
				}
				defer call.Close()
				var reply []byte
				if name, _ := iwire.ServiceName(call.Frame); strings.HasPrefix(name, "abstraction.storage/") {
					reply, err = swire.ServeEndpoint(call.Frame, "openabstractions", "", &swire.ContentReaderDispatcher{Handler: host}, &swire.ContentWriterDispatcher{Handler: host})
				} else {
					reply, err = iwire.ServeEndpoint(call.Frame, "openabstractions", "", &iwire.ChatV4Dispatcher{Handler: host})
				}
				if host.dropped.Load() {
					return
				}
				if err == nil {
					_ = call.Reply(reply)
				}
			})
		}
	})
	t.Cleanup(func() { cancel(); _ = sessions.Close(); workers.Wait() })
	return ctx, endpoint
}

// Each store failure of the shared table reaches the C++ caller as its
// kind: unavailable is retried, refused ends the request with the store's
// word, cannot_travel no store takes, full and forbidden are their own. A
// row whose answer the call's outcomes cannot carry, or whose transport
// status this host cannot cause, belongs to another language's connector.
func TestCppStoreFailuresReadAsWhatTheCallerSees(t *testing.T) {
	probe := os.Getenv("OA_CPP_CHAT_STORE_PROBE")
	if probe == "" {
		t.Skip("OA_CPP_CHAT_STORE_PROBE names no C++ chat store probe")
	}
	data, err := os.ReadFile(privateInput(t, "..", "..", "..", "openabstractions-flat", "abstraction-inference", "testdata", "store-failures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Rows []struct{ Call, How, Answer, Kind string }
	}
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	carried := func(call, word string) bool {
		var ok bool
		switch call {
		case "missing":
			_, ok = swire.ParseMissingOutcome(word)
		case "begin":
			_, ok = swire.ParseBeginOutcome(word)
		case "append":
			_, ok = swire.ParseAppendOutcome(word)
		case "commit":
			_, ok = swire.ParseCommitOutcome(word)
		}
		return ok
	}
	ran := 0
	for _, row := range table.Rows {
		var fail string
		switch {
		case row.How == "answer" && carried(row.Call, row.Answer):
			fail = row.Answer
		case row.How == "thrown":
			fail = row.Answer + ":thrown"
		case row.How == "stalled":
			fail = row.Answer + ":stalled"
		case row.How == "status" && row.Answer == "2":
			fail = ":dropped"
		default:
			continue
		}
		ran++
		t.Run(row.Call+" "+row.How+" "+row.Answer, func(t *testing.T) {
			host := newListHost()
			host.fail = [2]string{strings.ToUpper(row.Call[:1]) + row.Call[1:], fail}
			ctx, endpoint := serveListHost(t, host)
			out, err := exec.CommandContext(ctx, probe, "--store-fails", endpoint).Output()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			want := map[string]string{"unavailable": "unavailable", "refused": "refused", "cannot_travel": "cannot-travel", "full": "full", "forbidden": "forbidden"}[row.Kind]
			got := strings.TrimSpace(string(out))
			kind := strings.Fields(got)[0]
			// A store that refuses this program's chat text leaves a request
			// past one frame unable to travel inline: the caller reads
			// content:forbidden, as the Go client does.
			if kind == "cannot-travel" && strings.Contains(got, "content:forbidden") {
				kind = "forbidden"
			}
			if kind != want {
				t.Fatalf("the caller saw %q, want %s", got, want)
			}
		})
	}
	if ran == 0 {
		t.Fatal("no row of the shared table ran")
	}
}

// A store that never moves an append on leaves no staged upload behind:
// the C++ writer aborts each upload it started before answering
// unavailable, however often the caller tries again.
func TestCppStuckUploadsLeaveNothingStaged(t *testing.T) {
	probe := os.Getenv("OA_CPP_CHAT_STORE_PROBE")
	if probe == "" {
		t.Skip("OA_CPP_CHAT_STORE_PROBE names no C++ chat store probe")
	}
	host := newListHost()
	host.fail = [2]string{"Append", "out_of_order"}
	ctx, endpoint := serveListHost(t, host)
	for try := range 3 {
		out, err := exec.CommandContext(ctx, probe, "--store-fails", endpoint).Output()
		if err != nil || !strings.HasPrefix(string(out), "unavailable") {
			t.Fatalf("try %d: %q %v, want unavailable", try+1, out, err)
		}
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.begun == 0 || len(host.staging) != 0 {
		t.Fatalf("%d uploads begun, %d still staged", host.begun, len(host.staging))
	}
}

// toolListsSeq numbers the fixture endpoints of one test process.
var toolListsSeq atomic.Int64
