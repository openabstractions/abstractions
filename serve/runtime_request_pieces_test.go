package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// piecesRequest is the encoding of a chat@4 request of about three frames
// whose tool result is 2 MiB, as a client sends it in parts.
func piecesRequest(t *testing.T, result string) []byte {
	t.Helper()
	r := wire.RequestV4{Identity: acceptance.RequestIdentity{Key: "pieces"}, Target: wire.ChatTarget{Model: "m"}}
	r.Content.Guarantees = []wire.ChatGuarantee{}
	r.Content.Messages = []wire.ChatMessage{
		{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: strings.Repeat("words ", 600<<10/6)}}},
		{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolCall, CallID: "c1", Name: "read", Arguments: `{"path":"a"}`}}},
		{Role: wire.RoleTool, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolResult, CallID: "c1", Text: "@@result@@"}}},
		{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: strings.Repeat("more ", 600<<10/5)}}},
		{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "go on"}}},
	}
	quoted, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Replace(wire.EncodeRequestV4At(&r, 2), []byte(`"@@result@@"`), quoted, 1)
}

// stopsAfter reads src and fails with err once n bytes went.
type stopsAfter struct {
	src io.Reader
	n   int
	err error
}

func (s *stopsAfter) Read(p []byte) (int, error) {
	if s.n <= 0 {
		return 0, s.err
	}
	n, err := s.src.Read(p[:min(len(p), s.n)])
	s.n -= n
	return n, err
}

// recordedPieces is a request store that notes each digest committed.
func recordedPieces(store inference.PieceStore, digests *[]string) inference.PieceStore {
	return func(ctx context.Context, subject inference.Subject) (inference.PieceStage, error) {
		stage, err := store(ctx, subject)
		if err != nil {
			return nil, err
		}
		return recordedPiece{stage, digests}, nil
	}
}

type recordedPiece struct {
	inference.PieceStage
	digests *[]string
}

func (p recordedPiece) Commit(ctx context.Context) (string, func(bool), error) {
	digest, release, err := p.PieceStage.Commit(ctx)
	if err == nil {
		*p.digests = append(*p.digests, digest)
	}
	return digest, release, err
}

// A chat@4 Start in parts stores each list and its long tool result in the
// text store, sealed and as its caller wrote them: the writer reads each back
// under its digest and another program reads none. A sender that stops
// after the long text leaves no object of it, and what else it finished goes
// when it ends, save what the first request still holds.
func TestARequestInPartsIsStoredForItsWriter(t *testing.T) {
	content, _, subject := inputContent(t)
	if err := content.enableText(textStoreDir(t.TempDir()), textKeysForTest()); err != nil {
		t.Fatal(err)
	}
	content.report = func(err error) { t.Error(err) }
	result := strings.Repeat("résultat \"<\u2028\n", 2<<20/16)
	body := piecesRequest(t, result)
	streamed, err := inference.ReadStreamedChat(context.Background(), subject, bytes.NewReader(body), content.requestPieces(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer streamed.Release()
	sent := streamed.Request
	digests := append([]string(nil), sent.Content.MessageLists...)
	resultDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(result)))
	digests = append(digests, resultDigest)
	if len(sent.Content.MessageLists) == 0 {
		t.Fatalf("the chat travelled with no lists: %+v", sent.Content)
	}
	other := inference.Subject{Account: subject.Account, Program: subject.Program + ".other"}
	for _, digest := range digests {
		r, outcome := content.text.open(context.Background(), subject, digest)
		if outcome != inference.ContentResolved {
			t.Fatalf("%s reads %v for its writer", digest, outcome)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != digest {
			t.Fatalf("%s read back %d bytes of another digest: %v", digest, len(data), err)
		}
		if _, outcome := content.text.open(context.Background(), other, digest); outcome == inference.ContentResolved {
			t.Fatalf("another program read %s", digest)
		}
	}

	stopped := errors.New("the sender stopped")
	another := strings.Repeat("another \"<\n", 2<<20/11)
	body = piecesRequest(t, another)
	// The sender stops after the long text, in the next message: the text
	// was stored whole and goes when the request ends.
	at := bytes.Index(body, []byte("more more"))
	var finished []string
	_, err = inference.ReadStreamedChat(context.Background(), subject, &stopsAfter{src: bytes.NewReader(body), n: at + 1000, err: stopped}, recordedPieces(content.requestPieces(), &finished), nil)
	if !errors.Is(err, stopped) {
		t.Fatalf("a sender that stopped: %v", err)
	}
	if content.text.present(subject, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(another)))) {
		t.Fatal("the long text of a stopped request stayed")
	}
	if len(finished) == 0 {
		t.Fatal("the stopped request finished no list")
	}
	held := map[string]bool{}
	for _, digest := range digests {
		held[digest] = true
	}
	for _, digest := range finished {
		if present := content.text.present(subject, digest); present != held[digest] {
			t.Errorf("%s of the stopped request is present %v; the first request holds it %v", digest, present, held[digest])
		}
	}
}

// A program whose stored texts fill its share of the text table, and a
// disk without room, are no permission refusal: a chat@4 Start in parts
// answers invalid with the store's own words, as the gateway answers a chat
// body it could not store, and holds nothing.
func TestARequestInPartsWithoutRoomSaysSo(t *testing.T) {
	content, _, subject := inputContent(t)
	if err := content.enableText(textStoreDir(t.TempDir()), textKeysForTest()); err != nil {
		t.Fatal(err)
	}
	body := piecesRequest(t, strings.Repeat("résultat ", 2<<20/10))
	start := func() error {
		_, err := inference.ReadStreamedChat(context.Background(), subject, bytes.NewReader(body), content.requestPieces(), nil)
		return err
	}
	content.text.perProgram = 1
	err := start()
	var refused *inference.StreamOutcome
	if !errors.As(err, &refused) || refused.Outcome != wire.ChatStartOutcomeInvalid || !strings.HasPrefix(refused.Reason, "content:store_refused (") ||
		!strings.Contains(refused.Reason, "stored texts are at their limit") {
		t.Fatalf("a full text table: %v", err)
	}
	content.text.perProgram = 1 << 40
	defer func(read func(string) (uint64, uint64, error)) { localDownloadDiskSpace = read }(localDownloadDiskSpace)
	localDownloadDiskSpace = func(string) (uint64, uint64, error) { return 1 << 20, 1 << 40, nil }
	err = start()
	if !errors.As(err, &refused) || refused.Outcome != wire.ChatStartOutcomeInvalid || !strings.Contains(refused.Reason, "make room there and send it again") {
		t.Fatalf("a full disk: %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(content.text.dir, "text-*")); len(files) != 0 {
		t.Fatalf("a request without room left %d objects", len(files))
	}
}
