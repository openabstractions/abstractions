package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	rights "github.com/openabstractions/abstraction-rights/go"
	storage "github.com/openabstractions/abstraction-storage/go"
)

// questionGrant is one request that Allow on an app's question grants: the
// rule Connect writes and the words the question shows for it.
type questionGrant struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Words    string `json:"words"`
	Purpose  string `json:"purpose,omitempty"`
}

// questionGrants lists the requests of a manifest that Connect writes for
// the app name, once each, in grant order: the lines that let the app send
// tasks to an agent or start a conversation come first. The question shows
// exactly this list and Allow grants exactly it.
func questionGrants(catalog *rights.DefinitionCatalog, name string, requests []registration.RequestedPermission, facts grants.TierFacts, title func(string) string) []questionGrant {
	var list []questionGrant
	seen := map[string]bool{}
	for _, r := range requests {
		resource, ok := connectLegacyRequest(catalog, name, r, facts)
		if !ok || seen[r.Action+"\x00"+resource] {
			continue
		}
		seen[r.Action+"\x00"+resource] = true
		words, ok := questionRequestWords(r.Action, resource, title)
		if !ok {
			log.Printf("applications: %s requests %s on %s, which has no words for its question, so Allow does not grant it", name, r.Action, resource)
			continue
		}
		list = append(list, questionGrant{Action: r.Action, Resource: resource, Words: words, Purpose: appservice.CleanTitleText(r.Purpose)})
	}
	slices.SortStableFunc(list, func(a, b questionGrant) int {
		return questionGrantRank(a.Action) - questionGrantRank(b.Action)
	})
	return list
}

// questionRequestWords are a request's words in an app's question: the
// first-use words where they exist, else the words every served action has.
func questionRequestWords(action, resource string, title func(string) string) (string, bool) {
	if verb, object, ok := grants.FirstUseWordsTitled(action, resource, title); ok {
		return strings.TrimSpace(verb + " " + object), true
	}
	return grants.PersonWordsTitled(action, resource, title)
}

func questionGrantRank(action string) int {
	switch action {
	case grants.ApplicationMessageAction, grants.ApplicationMessageStartAction:
		return 0
	}
	return 1
}

// encodeQuestionGrants is the stored form of a list and its digest.
func encodeQuestionGrants(list []questionGrant) ([]byte, string) {
	raw, _ := json.Marshal(list)
	sum := sha256.Sum256(raw)
	return raw, "sha256:" + hex.EncodeToString(sum[:])
}

// questionGrantsIndex names, for each self-registration question that showed
// a list, the list's digest, and whether its Allow was carried out.
const questionGrantsIndexFile = "question-grants.json"

const questionGrantsIndexLimit = 1 << 20

type questionGrantsEntry struct {
	App string `json:"app"`
	// Program is the program key when the question is about a program that
	// carries the app.
	Program  string `json:"program,omitempty"`
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
	// FileKey and Image name the app's program file the question was about.
	FileKey string `json:"file_key,omitempty"`
	Image   string `json:"image,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

func (d *applicationDirectory) questionGrantsIndex() string {
	return filepath.Join(d.dir, questionGrantsIndexFile)
}

func decodeQuestionGrantsIndex(raw []byte) map[string]questionGrantsEntry {
	index := map[string]questionGrantsEntry{}
	if len(raw) != 0 && json.Unmarshal(raw, &index) != nil {
		log.Printf("applications: %s does not read; its questions grant nothing more", questionGrantsIndexFile)
		return map[string]questionGrantsEntry{}
	}
	return index
}

// readQuestionGrants reads the entry of question id.
func (d *applicationDirectory) readQuestionGrants(id string) (questionGrantsEntry, bool) {
	raw, err := os.ReadFile(d.questionGrantsIndex())
	if err != nil {
		return questionGrantsEntry{}, false
	}
	e, ok := decodeQuestionGrantsIndex(raw)[id]
	return e, ok
}

func (d *applicationDirectory) pendingQuestionGrants() map[string]questionGrantsEntry {
	raw, err := os.ReadFile(d.questionGrantsIndex())
	if err != nil {
		return nil
	}
	index := decodeQuestionGrantsIndex(raw)
	open := map[string]questionGrantsEntry{}
	for id, e := range index {
		if !e.Done {
			open[id] = e
		}
	}
	return open
}

// changeQuestionGrants edits the entry of question id; a nil result removes it.
func (d *applicationDirectory) changeQuestionGrants(ctx context.Context, id string, edit func(questionGrantsEntry, bool) *questionGrantsEntry) error {
	return cas.ChangeLimitContext(ctx, d.questionGrantsIndex(), questionGrantsIndexLimit, func(raw []byte) ([]byte, error) {
		index := decodeQuestionGrantsIndex(raw)
		current, ok := index[id]
		next := edit(current, ok)
		if next == nil {
			delete(index, id)
		} else {
			index[id] = *next
		}
		return json.Marshal(index)
	})
}

// grantListStore is the runtime's content store, where a question's list is
// kept under its digest.
func (d *applicationDirectory) grantListStore() (*storage.ContentStore, error) {
	root := filepath.Join(filepath.Dir(d.dir), "content")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return storage.NewContentStore("runtime-content", root)
}

// storeQuestionGrants keeps the list's bytes under digest.
func (d *applicationDirectory) storeQuestionGrants(raw []byte, digest string) error {
	store, err := d.grantListStore()
	if err != nil {
		return err
	}
	if _, ok := store.Find(digest); ok {
		return nil
	}
	ref, err := store.Place(digest, int64(len(raw)))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(store.Path(ref)), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(store.Path(ref), raw, 0o600); err != nil {
		return err
	}
	return store.Commit(ref)
}

// loadQuestionGrants reads the list kept under digest and checks its bytes.
func (d *applicationDirectory) loadQuestionGrants(digest string) ([]questionGrant, error) {
	store, err := d.grantListStore()
	if err != nil {
		return nil, err
	}
	ref, ok := store.Find(digest)
	if !ok {
		return nil, errors.New("the list is missing")
	}
	f, err := os.Open(store.Path(ref))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, questionGrantsIndexLimit+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("the list's bytes differ from its digest")
	}
	var list []questionGrant
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// currentQuestionGrants is the list Allow would grant name now, from its
// kept manifest. ok is false when the runtime cannot tell: no policy, or a
// manifest that does not read.
func (d *applicationDirectory) currentQuestionGrants(ctx context.Context, name string, facts grants.TierFacts) ([]questionGrant, bool) {
	if d.connectRules == nil || d.connectRules.policy == nil || d.connectRules.policy.Definitions == nil {
		return nil, false
	}
	if !d.lockRead(ctx) {
		return nil, false
	}
	var raw []byte
	if d.v3 != nil {
		raw = d.v3.files[name].Raw
	}
	d.mu.RUnlock()
	if raw == nil {
		return nil, false
	}
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registration.DecodeManifest(current)
	if err != nil {
		log.Printf("applications: the manifest of %s does not read, so its question lists no requests: %v", name, err)
		return nil, false
	}
	return questionGrants(d.connectRules.policy.Definitions, name, m.Requests, facts, d.applicationTitle), true
}

// questionGrantsDigest is the digest of the list Allow would grant name now.
func (d *applicationDirectory) questionGrantsDigest(ctx context.Context, name string, facts grants.TierFacts) (string, error) {
	list, ok := d.currentQuestionGrants(ctx, name, facts)
	if !ok {
		return "", errors.New("the manifest does not read")
	}
	_, digest := encodeQuestionGrants(list)
	return digest, nil
}

// questionFor reports whether entry is the list of the question about the
// self-registered entry name.
func (e questionGrantsEntry) questionFor(name string) bool {
	if e.Program != "" {
		return name == selfRegisteredProgramName(e.Program)
	}
	return name == e.App
}

// programApplication is the one app the pending program key carries.
func (d *applicationDirectory) programApplication(ctx context.Context, key string) (string, bool) {
	if !d.lockRead(ctx) {
		return "", false
	}
	defer d.mu.RUnlock()
	if d.v3 == nil {
		return "", false
	}
	record, ok := d.v3.programRecord(key)
	if !ok {
		return "", false
	}
	var apps []string
	for _, facet := range registrationReferences(record.Spec) {
		if facet.Kind == registration.FacetKindApplication && d.v3.entries[facet.Name].servesApplication(facet.Name) {
			apps = append(apps, facet.Name)
		}
	}
	if len(apps) != 1 {
		return "", false
	}
	return apps[0], true
}

// keptRevision is the app's current revision when the person's Keep answer
// to question enabled its current registration, asked at the entry's
// revision.
func (d *applicationDirectory) keptRevision(ctx context.Context, entry questionGrantsEntry, question string) (string, bool) {
	if !d.lockRead(ctx) {
		return "", false
	}
	defer d.mu.RUnlock()
	if d.v3 == nil {
		return "", false
	}
	e, ok := d.v3.entries[entry.App]
	f := d.v3.files[entry.App]
	if !ok || e.State != "enabled" || f.Source.FileKey != entry.FileKey || f.Image != entry.Image {
		return "", false
	}
	keep := e.OwnKeep
	if entry.Program != "" {
		keep = d.v3.programApprovals[entry.Program].OwnKeep
	}
	if keep.Question != question || keep.RequestedRevision != entry.Revision || keep.CommittedRevision != e.Revision {
		return "", false
	}
	return e.Revision, true
}

// questionProgramFile is the file key and image of name's program.
func (d *applicationDirectory) questionProgramFile(ctx context.Context, name string) (string, string) {
	if !d.lockRead(ctx) {
		return "", ""
	}
	defer d.mu.RUnlock()
	if d.v3 == nil {
		return "", ""
	}
	f := d.v3.files[name]
	return f.Source.FileKey, f.Image
}

// connectAnswerKey carries the person's answer that a Connect carries out.
type connectAnswerKey struct{}

type connectAnswer struct {
	id       string
	retained []string
	// digest is the manifest digest the answered question showed. The
	// Connect writes only while the registered manifest still has it; empty
	// checks nothing beyond the registration's revision.
	digest string
}
