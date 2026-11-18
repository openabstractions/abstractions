package main

import (
	"cmp"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/client"
	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	router "github.com/openabstractions/abstraction-router/go"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
	"image"
	"image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	mwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/machines"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// pairedModel is the model the stand-in server behind B offers.
const pairedModel = "fixture-chat:1b"

// pairedHost is the name A gives the host B offers.
const pairedHost = "machine-b/" + pairedLocalHost

// pairedLocalHost is B's own name for the stand-in model server.
const pairedLocalHost = "lmstudio"

// pairedRuntimeMemory is the committed memory each runtime process may hold.
const pairedRuntimeMemory = 1 << 30

// pairedRuntimeBuild is this source's runtime binary, built once per test
// process.
var pairedRuntimeBuild struct {
	once sync.Once
	path string
	err  error
}

// pairedRuntimeBinary builds this source's runtime as openabstractions, as
// it ships, into the checkout's .forks, where the next build replaces it.
func pairedRuntimeBinary(t *testing.T) string {
	t.Helper()
	pairedRuntimeBuild.once.Do(func() {
		dir, err := filepath.Abs(filepath.Join("..", ".forks", "paired-runtime"))
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err != nil {
			pairedRuntimeBuild.err = err
			return
		}
		bin := filepath.Join(dir, "openabstractions")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
			pairedRuntimeBuild.err = fmt.Errorf("build: %w\n%s", err, out)
			return
		}
		// The installer stages the host kinds beside the runtime.
		kinds, err := os.ReadFile(filepath.Join("..", "installer", "engines", "host-kinds.json"))
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "host-kinds.json"), kinds, 0o600)
		}
		if err != nil {
			pairedRuntimeBuild.err = err
			return
		}
		pairedRuntimeBuild.path, pairedRuntimeBuild.err = filepath.EvalSymlinks(bin)
	})
	if pairedRuntimeBuild.err != nil {
		t.Fatal(pairedRuntimeBuild.err)
	}
	return pairedRuntimeBuild.path
}

// pairedSide is one runtime of a pair: its own binary, state and process.
type pairedSide struct {
	name, state, bin string
	home             string
	options          runtimeFlags
	key              [32]byte
	address          string
	log              string
	stop             func()
	// operator is a program the runtime also admits as its operator.
	operator string
}

// pairedRuntimes is two runtimes paired on disk: A uses B's models, B
// serves them from the stand-in model server.
type pairedRuntimes struct {
	a, b  *pairedSide
	model gatewayFixtureEngine
}

// twoPairedRuntimes starts binA and binB, each as its own runtime process
// with its own state, paired so that A runs models on B. The pairing record
// is written on disk as the native ceremony leaves it; the ceremony itself,
// with its native question, is TestMachineControlNativePairAndRemove's.
// The only stand-in is the model server behind B: a separately launched
// process B verifies as an installed LM Studio, as it verifies a real one.
// Each runtime reads its own home folder, so neither finds an engine of
// this PC.
func twoPairedRuntimes(t *testing.T, binA, binB string) *pairedRuntimes {
	t.Helper()
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("two paired runtimes need native Program and loopback proof")
	}
	engine := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	a := preparePairedSide(t, "a", binA, `{"declared":true}`, t.TempDir())
	b := preparePairedSide(t, "b", binB, `{"declared":true}`, engine.home)
	b.address = freeLoopbackPort(t)
	a.firstStartIfOlder(t)
	b.firstStartIfOlder(t)
	seedPairing(t, a, b)
	b.start(t)
	a.start(t)
	return &pairedRuntimes{a: a, b: b, model: engine}
}

// firstStartIfOlder runs an older runtime once before its pairing is
// written, as it ran on its computer before the person paired it: it
// registers its own rights configuration, which the pairing then observes.
func (s *pairedSide) firstStartIfOlder(t *testing.T) {
	t.Helper()
	if _, older := pairedBinaryVersion.Load(s.bin); !older {
		return
	}
	s.firstStart(t)
}

// firstStart runs the runtime once and stops it after its router answers, as
// a computer runs it before the person changes its rights: the runtime saves
// its own permission marker first. A policy written before any start reads
// as an account the runtime has not adopted, and its automatic permissions
// stay unavailable.
func (s *pairedSide) firstStart(t *testing.T) {
	t.Helper()
	s.start(t)
	s.waitStarted(t)
	s.stop()
}

// waitStarted returns once the side's runtime router answers.
func (s *pairedSide) waitStarted(t *testing.T) {
	t.Helper()
	endpoint, err := runtimeRouterEndpoint(s.options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := pairedWait(t)
	defer cancel()
	// The runtime has started once its router answers, a refusal included.
	for {
		_, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).WithContext(ctx).Models(false)
		if err == nil || strings.Contains(err.Error(), "not permitted") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s never started: %v", s.name, err)
		case <-time.After(pairedPoll):
		}
	}
}

func preparePairedSide(t *testing.T, side, bin, hosts, home string) *pairedSide {
	t.Helper()
	owned, err := fileid.Resolve(context.Background(), fileid.Self, privatetest.Dir(t), fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(owned.Path(), "private")
	if err := layout.Ensure(state, state); err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
	writeStateFile(t, filepath.Join(state, "inference", inferenceHostsFile), hosts)
	name := fmt.Sprintf("pair-%s-%d-%d", side, os.Getpid(), gatedRuntimeSeq.Add(1))
	options, err := parseRuntimeWithEndpoints([]string{"--isolated", name, "--state-dir", state}, io.Discard, pairedEndpoint, pairedEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })
	// The profile's own folders, which the runtime finds through its home.
	for _, dir := range []string{filepath.Join("AppData", "Local"), filepath.Join("AppData", "Roaming")} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return &pairedSide{name: name, state: state, bin: bin, home: home, options: options, log: filepath.Join(owned.Path(), "runtime.log")}
}

// seedPairing writes both sides' pairing records and the rights B's
// activation applies, as a completed native pairing leaves them: A requests
// B's one host, B offers it to A's key.
func seedPairing(t *testing.T, a, b *pairedSide) {
	seedPairingNamed(t, a, b, "machine-b", "machine-a")
}

// seedPairingNamed is seedPairing with the names each side gives the other.
func seedPairingNamed(t *testing.T, a, b *pairedSide, nameOfB, nameOfA string) {
	t.Helper()
	ctx := t.Context()
	stateA, certA := pairingStateOf(t, ctx, a)
	stateB, certB := pairingStateOf(t, ctx, b)
	a.key, b.key = sha256.Sum256(certA.RawSubjectPublicKeyInfo), sha256.Sum256(certB.RawSubjectPublicKeyInfo)
	keysA := remote.PairKeys{Role: 1, LocalKey: a.key, PeerKey: b.key}
	keysB := remote.PairKeys{Role: 2, LocalKey: b.key, PeerKey: a.key}
	initiator, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindOneHostInference, Offer: mwire.MachineScopeKindNone, BindingName: nameOfB}, keysA)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := preparePairingProposal(mwire.MachinePreparation{Request: mwire.MachineScopeKindNone, Offer: mwire.MachineScopeKindOneHostInference, OfferHost: pairedLocalHost, NormalServiceAddress: b.address, BindingName: nameOfA}, keysB)
	if err != nil {
		t.Fatal(err)
	}
	transcript := sha256.Sum256([]byte("two paired runtimes"))
	consent := func(keys remote.PairKeys) *pairingConsent {
		return &pairingConsent{Operation: "fixture", Question: "fixture", Scope: "fixture", Program: "fixture", TextHash: strings.Repeat("a", 64), ExpectedRights: "fixture",
			Role: keys.Role, LocalKey: keys.LocalKey, PeerKey: keys.PeerKey, Transcript: transcript, Check: "123456", Initiator: initiator, Responder: responder, NativeYes: true, TransportComplete: true}
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	// B: the rules its native consent applies for A's key, and the revision
	// that observed them.
	hexA := hex.EncodeToString(a.key[:])
	_, local, _, err := pairingAgreement(consent(keysB).view())
	if err != nil {
		t.Fatal(err)
	}
	minimum := withSideRights(t, b, func(r *runtimeRights) string {
		for _, rule := range pairingPolicyRules(account.Uid, hexA, local) {
			if err := setSideRule(r, rule.Subject, rule.Action, rule.Resource); err != nil {
				t.Fatal(err)
			}
		}
		// The person's answer on B to the first picture A's key sends.
		for _, action := range []string{contentWriteAction, contentReadAction} {
			if err := setSideRule(r, rwire.Subject{Account: account.Uid, Program: "remote:" + hexA}, action, inference.InputResource(router.ProfileImage)); err != nil {
				t.Fatal(err)
			}
		}
		observed := r.policy.DecideForAtLeastRevisionContext(ctx, rwire.Subject{Account: account.Uid, Program: "remote:" + hexA}, remoteServeAction, "account", "")
		if observed.Decision.Outcome != rwire.DecisionOutcomePermitted || observed.ObservedRevision == "" {
			t.Fatalf("B's pairing rules: %+v", observed)
		}
		return observed.ObservedRevision
	})
	self := testProgram(t)
	tester := rwire.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(self)}
	withSideRights(t, b, func(r *runtimeRights) string {
		if err := setSideRule(r, tester, routerservice.ActionInventory, routerservice.ResourceInventory); err != nil {
			t.Fatal(err)
		}
		return ""
	})
	changePairing(t, ctx, stateB, func(d *pairingDocument) {
		d.Peers[hexA] = pairingPeerRecord{Certificate: certA.Raw, Transcript: transcript, State: "active", ActivationKind: "rights_applied", RightsEffect: "fixture",
			MinimumRevision: minimum, BindingName: nameOfA, Consent: consent(keysB)}
		d.ReceivingAddress = b.address
	})

	// A: B's host runs its models, and this test program may list and chat there.
	hexB := hex.EncodeToString(b.key[:])
	// 0.9.0 has no "Run models for this PC" and keeps no answer for it.
	runModels := pairingRunModelsAllowed
	if version, _ := pairedBinaryVersion.Load(a.bin); version == "0.9.0" {
		runModels = ""
	}
	changePairing(t, ctx, stateA, func(d *pairingDocument) {
		d.Peers[hexB] = pairingPeerRecord{Certificate: certB.Raw, Transcript: transcript, State: "active", ActivationKind: "native_no_grant", BindingName: nameOfB,
			PeerServiceAddress: b.address, Consent: consent(keysA), RunModels: runModels}
	})
	withSideRights(t, a, func(r *runtimeRights) string {
		chat, err := grants.FeatureRules(grants.Chat, grants.For{Hosts: []string{nameOfB + "/" + pairedLocalHost}})
		if err != nil {
			t.Fatal(err)
		}
		// A file whose hosts are bound already, as a runtime leaves it; a
		// name-only rule from before host binding is asked again instead.
		if err := r.policy.AdoptHostBindings(t.Context(), map[string]string{}); err != nil {
			t.Fatal(err)
		}
		subject := tester
		rules := [][2]string{{routerservice.ActionInventory, routerservice.ResourceInventory}}
		for _, rule := range chat {
			rules = append(rules, [2]string{rule.Action, rule.Resource})
		}
		// The router serves B's models on the paired runtime's own host.
		rules = append(rules, [2]string{inference.ActionComplete, inference.ResourceHost(nameOfB)})
		// The program stores the pictures it sends, as a person's first-use
		// answer allows it.
		rules = append(rules, [2]string{contentWriteAction, inference.InputResource(router.ProfileImage)}, [2]string{contentReadAction, inference.InputResource(router.ProfileImage)})
		for _, rule := range rules {
			if err := setSideRule(r, subject, rule[0], rule[1]); err != nil {
				t.Fatal(err)
			}
		}
		return ""
	})
}

func pairingStateOf(t *testing.T, ctx context.Context, side *pairedSide) (*runtimePairingState, *x509.Certificate) {
	t.Helper()
	root, err := credentialsState(side.options)
	if err != nil {
		t.Fatal(err)
	}
	useSidePairingKeyStore(t, side.options, root)
	// A runtime paired before, as B with both A and C, opens its state.
	open := createRuntimePairingState
	if _, err := os.Stat(filepath.Join(root, "pairing", "state.json")); err == nil {
		open = loadRuntimePairingState
	}
	state, err := open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	identity, _, err := state.identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return state, identity.Leaf
}

func changePairing(t *testing.T, ctx context.Context, state *runtimePairingState, edit func(*pairingDocument)) {
	t.Helper()
	revision, _, err := state.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.change(ctx, revision, func(d *pairingDocument) error { edit(d); return nil }); err != nil {
		t.Fatal(err)
	}
}

// withSideRights opens the side's rights policy with the runtime's own
// owner code, before that side's runtime starts.
func withSideRights(t *testing.T, side *pairedSide, use func(*runtimeRights) string) string {
	t.Helper()
	r, err := composeRights(side.options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	for _, action := range []string{remoteServeAction, contentReadAction, contentWriteAction} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.policy.EnableRevisionDecisions(rightsRevisionLabel(r.policy.BoxOwnApplications())); err != nil {
		t.Fatal(err)
	}
	return use(r)
}

// setSideRule registers action, as the runtime's composition does at its
// start, and permits it on resource for subject.
func setSideRule(r *runtimeRights, subject rwire.Subject, action, resource string) error {
	if err := r.policy.RegisterAction(action); err != nil {
		return err
	}
	return r.policy.Set(subject, action, resource, true)
}

// start runs the side's binary as its own runtime process, stopped by its
// PID when the test ends.
func (s *pairedSide) start(t *testing.T) {
	t.Helper()
	out, err := os.Create(s.log)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"serve", "runtime", "--isolated", s.name, "--state-dir", s.state}
	if s.operator != "" {
		args = append(args, "--operator-program", s.operator)
	}
	stop, err := startRuntimeProcess(t.Context(), s.bin, isolatedProgramArgs(t, s.bin, args...), homeEnv(s.home), out, pairedRuntimeMemory)
	out.Close()
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	s.stop = func() { once.Do(stop) }
	t.Cleanup(func() {
		defer s.stop()
		if t.Failed() {
			if raw, err := os.ReadFile(s.log); err == nil {
				t.Logf("runtime %s output:\n%s", s.name, tail(raw, 8<<10))
			}
			if endpoint, err := runtimeRouterEndpoint(s.options); err == nil {
				hosts, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).Hosts(true)
				for _, h := range hosts.Hosts {
					cause := ""
					if h.AvailabilityCause != nil {
						cause = fmt.Sprint(*h.AvailabilityCause)
					}
					t.Logf("runtime %s host %s up=%t servable=%t cause=%s why=%s full=%+v", s.name, h.Host, h.Up, h.Servable, cause, h.Why, h)
				}
				if err != nil {
					t.Logf("runtime %s hosts: %v", s.name, err)
				}
			}
			if raw, err := os.ReadFile(filepath.Join(s.state, "rights", "decisions.json")); err == nil {
				for _, m := range regexp.MustCompile(`[^{}]{0,200}host:[^{}]{0,200}`).FindAllString(string(raw), 20) {
					t.Logf("runtime %s rule: %s", s.name, m)
				}
			}
			raw, err := readRuntimeRecords(filepath.Join(s.state, "logging"))
			t.Logf("runtime %s records: %d bytes %v", s.name, len(raw), err)
			if err == nil {
				var lines []string
				for _, line := range strings.Split(string(raw), "\n") {
					if strings.Contains(line, "WARN") || strings.Contains(line, "ERROR") || strings.Contains(line, "pair") || strings.Contains(line, "host") || strings.Contains(line, "declar") || strings.Contains(line, "provider") || strings.Contains(line, "remote.call") {
						lines = append(lines, line)
					}
				}
				t.Logf("runtime %s records:\n%s", s.name, tail([]byte(strings.Join(lines, "\n")), 16<<10))
			}
		}
	})
}

// pairedWait ends at three quarters of the time the test has left, which
// leaves the rest to report what the runtimes did.
func pairedWait(t *testing.T) (context.Context, context.CancelFunc) {
	deadline, ok := t.Deadline()
	if !ok {
		return context.WithCancel(t.Context())
	}
	return context.WithDeadline(t.Context(), time.Now().Add(time.Until(deadline)*3/4))
}

// readRuntimeRecords reads the runtime's log records, its compressed
// history first.
func readRuntimeRecords(dir string) ([]byte, error) {
	var out []byte
	history, _ := filepath.Glob(filepath.Join(dir, "records.jsonl.history", "*.jsonl.gz"))
	for _, name := range history {
		f, err := os.Open(name)
		if err != nil {
			return out, err
		}
		z, err := gzip.NewReader(f)
		if err == nil {
			raw, _ := io.ReadAll(io.LimitReader(z, 64<<20))
			out = append(out, raw...)
		}
		f.Close()
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "records.jsonl")); err == nil {
		out = append(out, raw...)
	}
	return out, nil
}

func tail(b []byte, n int) []byte {
	if len(b) > n {
		return b[len(b)-n:]
	}
	return b
}

// models lists the models the side's router offers, waiting within the
// test's deadline until want is among them.
func (s *pairedSide) waitModel(t *testing.T, want func(routerclient.ModelsSnapshot) bool) routerclient.ModelsSnapshot {
	t.Helper()
	endpoint, err := runtimeRouterEndpoint(s.options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := pairedWait(t)
	defer cancel()
	client := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint})
	var last routerclient.ModelsSnapshot
	var lastErr error
	for ctx.Err() == nil {
		was := fmt.Sprintf("%+v %v", last.Models, lastErr)
		last, lastErr = client.WithContext(ctx).Models(true)
		if now := fmt.Sprintf("%+v %v", last.Models, lastErr); now != was {
			t.Logf("%s models: %s", s.name, now)
		}
		if lastErr == nil && want(last) {
			return last
		}
		select {
		case <-ctx.Done():
		case <-time.After(pairedPoll):
		}
	}
	t.Fatalf("%s never listed the model: %+v %v", s.name, last, lastErr)
	return last
}

// homeEnv is this process's environment with home as the user's home
// folder.
func homeEnv(home string) []string {
	env := []string{}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.EqualFold(name, "USERPROFILE") && name != "HOME" {
			env = append(env, kv)
		}
	}
	return append(env, "USERPROFILE="+home, "HOME="+home)
}

// A lists the model the server behind B offers, through the pairing.
func TestTwoRuntimesAListsBsModel(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	pair := twoPairedRuntimes(t, bin, bin)
	pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		text := fmt.Sprintf("%+v", s)
		return strings.Contains(text, pairedModel) && strings.Contains(text, "machine-b")
	})
}

// pairedChat is a Go application's chat on side s: chat@3 and the content
// store resolved on that runtime, as the Go library's recipe does.
func (s *pairedSide) pairedChat(t *testing.T) *inferenceclient.ChatV3 {
	t.Helper()
	chat, _ := s.pairedChatStore(t)
	return chat
}

// pairedChatStore is pairedChat and the store it uploads stored lists to.
func (s *pairedSide) pairedChatStore(t *testing.T) (*inferenceclient.ChatV3, inferenceclient.ChatV3Store) {
	t.Helper()
	ctx, cancel := pairedWait(t)
	defer cancel()
	machine := client.New(s.options.endpoint)
	bind := func(contract string) listen.FrameClient {
		binding, err := machine.ResolveService(ctx, contract, client.Requirements{})
		if err != nil {
			t.Fatalf("%s on %s: %v", contract, s.name, err)
		}
		return binding.Transport()
	}
	store := inferenceclient.ChatV3Store{
		Reader: storageclient.NewWithTransport(bind("abstraction.storage/content-reader@1")),
		Writer: storageclient.NewWriterWithTransport(bind("abstraction.storage/content-writer@1")),
	}
	return inferenceclient.NewChatV3WithTransport(bind("abstraction.inference/chat@3")).WithStore(store), store
}

// pairedReply is one paired turn's answer: its text parts and its result.
type pairedReply struct {
	Result wire.ChatResult
	Text   string
}

// pairedAnswer reads the accepted request id's events to its end.
func pairedAnswer(ctx context.Context, chat *inferenceclient.ChatV3, id string) (pairedReply, error) {
	var reply pairedReply
	for cursor := int64(0); ; {
		page, err := chat.Observe(ctx, id, cursor, 256, 65536, 25000)
		if err != nil {
			return reply, err
		}
		if page.Outcome != wire.PageOutcomePage {
			return reply, fmt.Errorf("observe: %s", page.Outcome)
		}
		for _, e := range page.Events {
			if e.Kind == wire.ChatEventKindPart && e.Part != nil && e.Part.Kind == wire.ChatPartKindText {
				reply.Text += e.Part.Text
			}
			if e.Kind == wire.ChatEventKindEnd && e.End != nil {
				reply.Result = *e.End
				return reply, nil
			}
		}
		if page.AtEnd {
			return reply, errors.New("observe: the request ended with no result")
		}
		cursor = page.Next
	}
}

// longPairedChat is a chat of about mib MiB in 2 KiB messages, with its hash
// as the stand-in host computes it: each message's text, joined by a zero.
func longPairedChat(mib int) ([]wire.ChatMessage, string) {
	count := mib << 9
	messages := make([]wire.ChatMessage, 0, count)
	sum := sha256.New()
	for i := range count {
		role := wire.RoleUser
		if i%2 == 1 {
			role = wire.RoleAssistant
		}
		text := fmt.Sprintf("%d ", i) + strings.Repeat("x", 2040)
		if i > 0 {
			sum.Write([]byte{0})
		}
		sum.Write([]byte(text))
		messages = append(messages, wire.ChatMessage{Role: role, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: text}}})
	}
	return messages, hex.EncodeToString(sum.Sum(nil))
}

var pairedTurnSeq int

// turn sends one chat turn from chat and waits for its answer.
func pairedTurn(t *testing.T, chat *inferenceclient.ChatV3, messages []wire.ChatMessage) pairedReply {
	t.Helper()
	return pairedTurnWith(t, chat, wire.ChatContentV4{Messages: messages})
}

// pairedTurnWith sends one chat turn of content and waits for its answer.
func pairedTurnWith(t *testing.T, chat *inferenceclient.ChatV3, content wire.ChatContentV4) pairedReply {
	t.Helper()
	ctx, cancel := pairedWait(t)
	defer cancel()
	window, err := chat.GetHistoryWindow(ctx)
	if err != nil || window.Window == nil {
		t.Fatalf("history window: %+v %v", window, err)
	}
	pairedTurnSeq++
	key := acceptance.RequestIdentity{Key: fmt.Sprintf("paired-turn-%d", pairedTurnSeq), HistoryEpoch: window.Window.HistoryEpoch}
	admission, err := chat.StartV4(ctx, wire.RequestV4{Identity: key, Target: wire.ChatTarget{Model: pairedModel}, Content: content})
	if err != nil || admission.Outcome != wire.ChatStartOutcomeAccepted {
		t.Fatalf("start: %+v %v", admission, err)
	}
	reply, err := pairedAnswer(ctx, chat, admission.Request)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	return reply
}

// An 8 MiB chat from a program on A reaches the model server behind B
// byte-equal, its text travelling as stored lists through both stores.
func TestTwoRuntimesLongChatArrivesWhole(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	pair := twoPairedRuntimes(t, bin, bin)
	pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	messages, hash := longPairedChat(8)
	reply := pairedTurn(t, pair.a.pairedChat(t), messages)
	if reply.Result.Outcome != wire.ChatResultOutcomeCompleted || reply.Text != "ok" {
		t.Fatalf("answer: %+v %q", reply.Result, reply.Text)
	}
	received := takeLongChatReceived(t, pair.model.base)
	if len(received) != 1 || received[0].Hash != hash || received[0].Messages != len(messages) {
		t.Fatalf("the host received %+v, the program sent %d messages hashing %s", received, len(messages), hash)
	}
	t.Logf("host body %d bytes for %d messages", received[0].Bytes, received[0].Messages)
}

// bothWays runs check once with first serving and once with second serving:
// the runtime that serves is B, the one whose program asks is A.
func bothWays(t *testing.T, first, second string, check func(t *testing.T, pair *pairedRuntimes)) {
	t.Helper()
	for _, way := range []struct{ name, a, b string }{{"first-asks", first, second}, {"second-asks", second, first}} {
		t.Run(way.name, func(t *testing.T) {
			pair := twoPairedRuntimes(t, way.a, way.b)
			pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
				return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
			})
			check(t, pair)
		})
	}
}

// storedBytes is the size of B's chat text store: what A has sent it.
func (s *pairedSide) storedBytes(t *testing.T) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(textStoreDir(s.state), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			total += info.Size()
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return total
}

// The second turn of an 8 MiB chat carries only its new message to B: B's
// store grows by about that message, and the model server still receives
// the whole chat.
func TestTwoRuntimesSecondTurnSendsOnlyWhatIsNew(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	bothWays(t, bin, bin, func(t *testing.T, pair *pairedRuntimes) {
		chat := pair.a.pairedChat(t)
		messages, _ := longPairedChat(8)
		if reply := pairedTurn(t, chat, messages); reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			t.Fatalf("first turn: %+v", reply.Result)
		}
		before := pair.b.storedBytes(t)
		next := strings.Repeat("y", 4<<10)
		messages = append(messages,
			wire.ChatMessage{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "ok"}}},
			wire.ChatMessage{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: next}}})
		if reply := pairedTurn(t, chat, messages); reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			t.Fatalf("second turn: %+v", reply.Result)
		}
		grew := pair.b.storedBytes(t) - before
		received := takeLongChatReceived(t, pair.model.base)
		if len(received) != 2 || received[1].Messages != len(messages) {
			t.Fatalf("the host received %+v", received)
		}
		// The new text, its list and their records; a resent chat is 8 MiB.
		if grew > 256<<10 {
			t.Fatalf("B's store grew %d bytes for a second turn of %d new bytes", grew, len(next))
		}
		t.Logf("second turn: B stored %d bytes; the host read %d", grew, received[1].Bytes)
	})
}

// pairedPicture is a PNG of noise, about mib MiB, and its sha256.
func pairedPicture(t *testing.T, mib int) ([]byte, string) {
	t.Helper()
	side := 512
	for side*side*4 < mib<<20 {
		side *= 2
	}
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	state := uint32(1)
	for i := range img.Pix {
		state = state*1664525 + 1013904223
		img.Pix[i] = byte(state >> 24)
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out.Bytes())
	return out.Bytes(), hex.EncodeToString(sum[:])
}

// A picture a program on A stored reaches the model server behind B
// byte-equal.
func TestTwoRuntimesPictureArrivesWhole(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	picture, digest := pairedPicture(t, 4)
	listed, listedDigest := pairedPicture(t, 1)
	bothWays(t, bin, bin, func(t *testing.T, pair *pairedRuntimes) {
		ctx, cancel := pairedWait(t)
		defer cancel()
		writer := pair.a.pairedWriter(t)
		if _, err := writer.Write(ctx, "paired-picture-request", "sha256:"+digest, bytes.NewReader(picture), int64(len(picture))); err != nil {
			t.Fatalf("store the picture on A: %v", err)
		}
		reply := pairedTurn(t, pair.a.pairedChat(t), []wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{
			{Kind: wire.PartKindText, Text: "what is this?"},
			{Kind: wire.PartKindImage, Digest: "sha256:" + digest, MediaType: "image/png"}}}})
		if reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			t.Fatalf("answer: %+v", reply.Result)
		}
		received := takeLongChatReceived(t, pair.model.base)
		if len(received) != 1 || len(received[0].Images) != 1 || received[0].Images[0] != digest {
			t.Fatalf("the host received %+v, the program sent a picture hashing %s", received, digest)
		}
		// The next chat outgrows one frame. Its picture, which B does not hold,
		// stands in a stored message list.
		if _, err := writer.Write(ctx, "paired-listed-picture", "sha256:"+listedDigest, bytes.NewReader(listed), int64(len(listed))); err != nil {
			t.Fatalf("store the long chat's picture on A: %v", err)
		}
		history, _ := longPairedChat(4)
		history = append([]wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{
			{Kind: wire.PartKindText, Text: "what is this?"},
			{Kind: wire.PartKindImage, Digest: "sha256:" + listedDigest, MediaType: "image/png"}}}}, history...)
		if reply = pairedTurn(t, pair.a.pairedChat(t), history); reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			t.Fatalf("answer to the long chat with a picture: %+v", reply.Result)
		}
		received = takeLongChatReceived(t, pair.model.base)
		if len(received) != 1 || len(received[0].Images) != 1 || received[0].Images[0] != listedDigest {
			t.Fatalf("the host received %+v for the long chat, the program sent a picture hashing %s", received, listedDigest)
		}
	})
}

// A chat of 8 MiB with a 3 MiB tool result, a tool list over 1 MiB and a
// picture B's store lacks reaches the model server behind B whole. B reads
// at most one frame of 1 MiB per call, so the chat crossed in stored parts.
func TestPairedChatOfAnySizeArrivesWhole(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	pair := twoPairedRuntimes(t, bin, bin)
	pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	ctx, cancel := pairedWait(t)
	defer cancel()
	picture, pictureDigest := pairedPicture(t, 1)
	if _, err := pair.a.pairedWriter(t).Write(ctx, "paired-any-size-picture", "sha256:"+pictureDigest, bytes.NewReader(picture), int64(len(picture))); err != nil {
		t.Fatalf("store the picture on A: %v", err)
	}
	history, _ := longPairedChat(5)
	result := strings.Repeat("r", 3<<20)
	messages := append([]wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{
		{Kind: wire.PartKindText, Text: "what is this?"},
		{Kind: wire.PartKindImage, Digest: "sha256:" + pictureDigest, MediaType: "image/png"}}}}, history...)
	messages = append(messages,
		wire.ChatMessage{Role: wire.RoleAssistant, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolCall, CallID: "call-1", Name: "read_file", Arguments: "{}"}}},
		wire.ChatMessage{Role: wire.RoleTool, Parts: []wire.ChatInputPart{{Kind: wire.PartKindToolResult, CallID: "call-1", Text: result}}})
	texts := make([]string, 0, len(messages))
	for _, m := range messages {
		text := ""
		for _, part := range m.Parts {
			if part.Kind == wire.PartKindText || part.Kind == wire.PartKindToolResult {
				text += part.Text
			}
		}
		texts = append(texts, text)
	}
	sum := sha256.Sum256([]byte(strings.Join(texts, "\x00")))
	tools := make([]wire.ChatTool, 0, 1100)
	toolSum := sha256.New()
	for i := range 1100 {
		description := fmt.Sprintf("tool %d ", i) + strings.Repeat("d", 1000)
		toolSum.Write([]byte(description))
		tools = append(tools, wire.ChatTool{Name: fmt.Sprintf("tool_%d", i), Description: description, Parameters: `{"type":"object"}`})
	}
	reply := pairedTurnWith(t, pair.a.pairedChat(t), wire.ChatContentV4{Messages: messages, Tools: tools})
	if reply.Result.Outcome != wire.ChatResultOutcomeCompleted || reply.Text != "ok" {
		t.Fatalf("answer: %+v %q", reply.Result, reply.Text)
	}
	received := takeLongChatReceived(t, pair.model.base)
	if len(received) != 1 || received[0].Hash != hex.EncodeToString(sum[:]) || received[0].Messages != len(messages) {
		t.Fatalf("the host received %+v, the program sent %d messages", received, len(messages))
	}
	if len(received[0].Images) != 1 || received[0].Images[0] != pictureDigest {
		t.Fatalf("the host received pictures %v, the program sent %s", received[0].Images, pictureDigest)
	}
	if received[0].Tools != hex.EncodeToString(toolSum.Sum(nil)) {
		t.Fatal("the host received other tools than the program sent")
	}
}

// pairedWriter is a Go application's content writer on side s.
func (s *pairedSide) pairedWriter(t *testing.T) *storageclient.Writer {
	t.Helper()
	ctx, cancel := pairedWait(t)
	defer cancel()
	binding, err := client.New(s.options.endpoint).ResolveService(ctx, "abstraction.storage/content-writer@1", client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	return storageclient.NewWriterWithTransport(binding.Transport())
}

// An upload to B cut by B's restart resumes: the turn the cut ended reads
// as B being unreachable, the program's next attempt of the same request
// completes, and B stores the chat about once, the part before the cut kept.
func TestTwoRuntimesCutUploadResumes(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	pair := twoPairedRuntimes(t, bin, bin)
	pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	messages, hash := longPairedChat(32)
	chat := pair.a.pairedChat(t)
	request := pairedRequest(t, chat, messages)
	done := make(chan pairedReply, 1)
	go func() {
		defer close(done)
		ctx, cancel := pairedWait(t)
		defer cancel()
		admission, err := chat.StartV4(ctx, request)
		if err != nil || admission.Outcome != wire.ChatStartOutcomeAccepted {
			t.Errorf("start: %+v %v", admission, err)
			return
		}
		reply, err := pairedAnswer(ctx, chat, admission.Request)
		if err != nil {
			t.Errorf("answer: %v", err)
			return
		}
		done <- reply
	}()
	// Cut once B holds part of the chat.
	ctx, cancel := pairedWait(t)
	defer cancel()
	for pair.b.storedBytes(t) < 4<<20 {
		select {
		case <-ctx.Done():
			t.Fatalf("B never stored 4 MiB: %d", pair.b.storedBytes(t))
		case <-time.After(pairedPoll):
		}
	}
	cut := pair.b.storedBytes(t)
	pair.b.stop()
	pair.b.start(t)
	reply, ok := <-done
	if !ok {
		t.Fatal("the cut turn has no answer")
	}
	if reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
		if reply.Result.Cause != "remote:unreachable" && reply.Result.Cause != "remote:uncertain" {
			t.Fatalf("answer after the cut: %+v", reply.Result)
		}
		pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
			return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
		})
		ctx, cancel := pairedWait(t)
		defer cancel()
		request.Identity.Attempt++
		admission, err := chat.StartV4(ctx, request)
		if err != nil || admission.Outcome != wire.ChatStartOutcomeAccepted {
			t.Fatalf("next attempt: %+v %v", admission, err)
		}
		if reply, err = pairedAnswer(ctx, chat, admission.Request); err != nil || reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
			t.Fatalf("next attempt's answer: %+v %v", reply.Result, err)
		}
	}
	received := takeLongChatReceived(t, pair.model.base)
	if len(received) != 1 || received[0].Hash != hash {
		t.Fatalf("the host received %+v, the program sent a chat hashing %s", received, hash)
	}
	// A resent whole chat would leave B with 32 MiB plus the cut part.
	if total := pair.b.storedBytes(t); total > 33<<20+cut/8 {
		t.Fatalf("B stored %d bytes for a 32 MiB chat cut at %d", total, cut)
	}
}

// pairedRequest is one chat turn's request on chat, under a fresh key.
func pairedRequest(t *testing.T, chat *inferenceclient.ChatV3, messages []wire.ChatMessage) wire.RequestV4 {
	t.Helper()
	ctx, cancel := pairedWait(t)
	defer cancel()
	window, err := chat.GetHistoryWindow(ctx)
	if err != nil || window.Window == nil {
		t.Fatalf("history window: %+v %v", window, err)
	}
	pairedTurnSeq++
	key := acceptance.RequestIdentity{Key: fmt.Sprintf("paired-turn-%d", pairedTurnSeq), HistoryEpoch: window.Window.HistoryEpoch}
	return wire.RequestV4{Identity: key, Target: wire.ChatTarget{Model: pairedModel}, Content: wire.ChatContentV4{Messages: messages}}
}

// pairedPoll is how often a wait looks again at a list or a growing store.
// It bounds no wait: each wait ends at the test's own deadline.
const pairedPoll = 50 * time.Millisecond

// pairedOlderRuntimes are the published releases the current runtime must
// pair with, by version: 0.9.0's openabstractions.exe from
// .forks/release/previous/0.9.0, or the one OA_PAIRED_RUNTIME_0_9_0 names.
// An unreleased preview is no older peer. A release whose program is
// missing is left out with a log line naming where it was looked for; a
// test left with none says it was not run.
func pairedOlderRuntimes(t *testing.T) map[string]string {
	t.Helper()
	// The older runtimes named here are the Windows release's
	// openabstractions.exe; another system has no published one to run.
	if runtime.GOOS != "windows" {
		t.Skip("the published older runtimes are Windows builds")
	}
	common, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	previous := filepath.Join(filepath.Dir(strings.TrimSpace(string(common))), ".forks", "release", "previous")
	out := map[string]string{"0.9.0": cmp.Or(os.Getenv("OA_PAIRED_RUNTIME_0_9_0"), filepath.Join(previous, "0.9.0", "openabstractions.exe"))}
	for version, path := range out {
		if _, err := os.Stat(path); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			t.Logf("not run: %s's programs are missing: no runtime at %q", version, path)
			delete(out, version)
			continue
		}
		// Each runtime runs from its own folder; 0.9.0 stages no host kinds.
		dir := t.TempDir()
		raw, err := os.ReadFile(path)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "openabstractions.exe"), raw, 0o700)
		}
		if err != nil {
			t.Fatal(err)
		}
		out[version] = filepath.Join(dir, "openabstractions.exe")
		pairedBinaryVersion.Store(out[version], version)
	}
	return out
}

// pairedBinaryVersion is the published version of an older runtime binary,
// by its path.
var pairedBinaryVersion sync.Map

// Each direction between this source and an older runtime ends with one
// stated outcome. The older side's pairing is written by this source.
//   - The current A asks an older B: the older B refuses the pairing
//     minimum this source writes for it, A reads B as not reachable, and
//     both chats are refused with no_host router:not-here.
//   - An older A asks the current B: A lists B's model, and the short chat
//     is refused with no_host router:unauthorised, because the older A keeps
//     no answer for "Run models for this PC". The 8 MiB chat cannot
//     travel: the older A stores no chat text for this program and one frame
//     holds 1 MiB.
func TestTwoRuntimesOlderPeerRefusedWithReason(t *testing.T) {
	olders := pairedOlderRuntimes(t)
	if len(olders) == 0 {
		t.Skip("SKIPPED, NOT PASSED: not run: 0.9.0's programs are missing; this pairing is not run")
	}
	current := pairedRuntimeBinary(t)
	hello := []wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "hello"}}}}
	sum := sha256.Sum256([]byte("hello"))
	for version, older := range olders {
		t.Run(version, func(t *testing.T) {
			for _, way := range []struct{ name, a, b, short, long string }{
				{"current-asks", current, older, "refused: no_host router:not-here", "refused: no_host router:not-here"},
				{"older-asks", older, current, "refused: no_host router:unauthorised", "cannot travel: content:forbidden"},
			} {
				t.Run(way.name, func(t *testing.T) {
					pair := twoPairedRuntimes(t, way.a, way.b)
					if way.a == current {
						pair.a.waitHostRow(t, "machine-b")
					} else {
						pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool { return strings.Contains(fmt.Sprintf("%+v", s), pairedModel) })
					}
					if got := pairedChatOutcome(t, pair, hello, hex.EncodeToString(sum[:])); got != way.short {
						t.Errorf("short chat: %s, want %s", got, way.short)
					}
					messages, hash := longPairedChat(8)
					if got := pairedChatOutcome(t, pair, messages, hash); got != way.long {
						t.Errorf("8 MiB chat: %s, want %s", got, way.long)
					}
				})
			}
		})
	}
}

// pairedChatOutcome sends messages from a program on A and names how the
// chat ended: "answered" when B's model server received the whole chat,
// "no chat@3" for an A that offers none, "cannot travel: <reason>" when the
// library refuses to send it, "refused: <outcome> <reason>" for a refused
// start and "ended: <cause>" for a chat that ended without an answer.
func pairedChatOutcome(t *testing.T, pair *pairedRuntimes, messages []wire.ChatMessage, hash string) string {
	t.Helper()
	t.Logf("%s lists %+v", pair.a.name, pair.a.waitModel(t, func(routerclient.ModelsSnapshot) bool { return true }).Models)
	ctx, cancel := pairedWait(t)
	defer cancel()
	if _, err := client.New(pair.a.options.endpoint).ResolveService(ctx, "abstraction.inference/chat@3", client.Requirements{}); err != nil {
		t.Logf("%s offers no chat@3: %v", pair.a.name, err)
		return "no chat@3"
	}
	chat := pair.a.pairedChat(t)
	admission, err := chat.StartV4(ctx, pairedRequest(t, chat, messages))
	if errors.Is(err, inferenceclient.ErrRequestCannotTravel) {
		t.Logf("cannot travel: %v", err)
		_, detail, _ := strings.Cut(err.Error(), "(")
		reason, _, _ := strings.Cut(detail, ": ")
		return "cannot travel: " + reason
	}
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if admission.Outcome != wire.ChatStartOutcomeAccepted {
		return fmt.Sprintf("refused: %s %s", admission.Outcome, admission.Reason)
	}
	reply, err := pairedAnswer(ctx, chat, admission.Request)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
		return "ended: " + reply.Result.Cause
	}
	if received := takeLongChatReceived(t, pair.model.base); len(received) != 1 || received[0].Hash != hash {
		t.Fatalf("the host received %+v, the program sent a chat hashing %s", received, hash)
	}
	return "answered"
}

// A pair on the published 0.9.0 runtime, then one side updated to the current
// one while the other stays. In both directions the chat is refused with
// no_host and B's model server receives nothing. An updated A reads the older
// B as not reachable and says router:not-here. The older A's own reason
// depends on how much of B it has read by then.
func TestTwoRuntimesUpdatedSideRefusedNotHere(t *testing.T) {
	older, ok := pairedOlderRuntimes(t)["0.9.0"]
	if !ok {
		t.Skip("SKIPPED, NOT PASSED: not run: 0.9.0's programs are missing; the update of one side is not run")
	}
	current := pairedRuntimeBinary(t)
	for _, updated := range []string{"a", "b"} {
		t.Run(updated, func(t *testing.T) {
			pair := twoPairedRuntimes(t, older, older)
			side := map[string]*pairedSide{"a": pair.a, "b": pair.b}[updated]
			side.stop()
			side.bin = current
			side.start(t)
			hello := []wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "hello"}}}}
			if updated == "a" {
				pair.a.waitHostRow(t, "machine-b")
			}
			sum := sha256.Sum256([]byte("hello"))
			want := "refused: no_host router:not-here"
			if updated == "b" {
				want = "refused: no_host "
			}
			if got := pairedChatOutcome(t, pair, hello, hex.EncodeToString(sum[:])); !strings.HasPrefix(got, want) {
				t.Errorf("chat: %s, want %s", got, want)
			}
			if received := takeLongChatReceived(t, pair.model.base); len(received) != 0 {
				t.Errorf("B's model server received %+v", received)
			}
		})
	}
}

// A's list shows B as a working computer for the program that may use it.
func TestPairedHostListedAsWorking(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	pair := twoPairedRuntimes(t, bin, bin)
	pair.a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	endpoint, err := runtimeRouterEndpoint(pair.a.options)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).Hosts(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts.Hosts {
		if h.Host == "machine-b" {
			if !h.Up || !h.Servable || h.AvailabilityCause != nil {
				t.Fatalf("B's row: %+v", h)
			}
			return
		}
	}
	t.Fatalf("no row for B in %+v", hosts.Hosts)
}

// A asks for a model only C has, where B is paired with A and with C and has
// no model server of its own: no computer of A's can serve it, and C sees no
// request. A chat never travels on from the computer that received it.
func TestPairedRequestNeverTravelsOn(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("paired runtimes need native Program and loopback proof")
	}
	engine := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	a := preparePairedSide(t, "a", bin, `{"declared":true}`, t.TempDir())
	b := preparePairedSide(t, "b", bin, `{"declared":true}`, t.TempDir())
	c := preparePairedSide(t, "c", bin, `{"declared":true}`, engine.home)
	b.address, c.address = freeLoopbackPort(t), freeLoopbackPort(t)
	// B pairs with C first: B's rules for A are then set after B's host
	// bindings, as a later pairing sets them.
	seedPairingNamed(t, b, c, "machine-c", "machine-b")
	seedPairing(t, a, b)
	c.start(t)
	b.start(t)
	a.start(t)
	// B lists C's model, so a request on B could reach it.
	b.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	// A's own router answers once A is up.
	a.waitModel(t, func(routerclient.ModelsSnapshot) bool { return true })
	if got := a.models(t); strings.Contains(fmt.Sprintf("%+v", got), pairedModel) {
		t.Fatalf("A lists C's model through B: %+v", got)
	}
	chat := a.pairedChat(t)
	ctx, cancel := pairedWait(t)
	defer cancel()
	admission, err := chat.StartV4(ctx, pairedRequest(t, chat, []wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "hello"}}}}))
	if err != nil {
		t.Fatal(err)
	}
	if admission.Outcome == wire.ChatStartOutcomeAccepted {
		reply, err := pairedAnswer(ctx, chat, admission.Request)
		t.Fatalf("A's chat was served: %+v %+v %v", admission, reply.Result, err)
	}
	if received := takeLongChatReceived(t, engine.base); len(received) != 0 {
		t.Fatalf("C's model server received %+v", received)
	}
	t.Logf("refused: %s %s", admission.Outcome, admission.Reason)
}

// waitHostRow waits within the test's deadline until side s has read the
// row of host from that host's own answer or its absence, and logs it.
func (s *pairedSide) waitHostRow(t *testing.T, host string) {
	t.Helper()
	endpoint, err := runtimeRouterEndpoint(s.options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := pairedWait(t)
	defer cancel()
	client := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint})
	for {
		hosts, err := client.Hosts(true)
		for _, h := range hosts.Hosts {
			if err == nil && h.Host == host && (h.Up || h.Why != "") {
				t.Logf("%s reads %s: up=%t servable=%t why=%s", s.name, host, h.Up, h.Servable, h.Why)
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s never read %s: %+v %v", s.name, host, hosts, err)
		case <-time.After(pairedPoll):
		}
	}
}

// models is one read of side s's router models, as the test program.
func (s *pairedSide) models(t *testing.T) routerclient.ModelsSnapshot {
	t.Helper()
	endpoint, err := runtimeRouterEndpoint(s.options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := pairedWait(t)
	defer cancel()
	got, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).WithContext(ctx).Models(false)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A's chat to B runs on B's own model server while B is also paired with C
// and declares an online service, both holding the same model: neither sees
// a request, and B's servers as A reads them include neither.
func TestPairedRequestStaysOnB(t *testing.T) {
	bin := pairedRuntimeBinary(t)
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("paired runtimes need native Program and loopback proof")
	}
	engineB := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	engineC := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	online := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	a := preparePairedSide(t, "a", bin, `{"declared":true}`, t.TempDir())
	hostsB, err := json.Marshal(map[string]any{"declared": true, "hosted": []map[string]any{{
		"name": "online", "base": online.base + "/v1", "wire": router.WireOpenAICompatible, "credential": "online-service", "profiles": []string{router.ProfileChat}}}})
	if err != nil {
		t.Fatal(err)
	}
	b := preparePairedSide(t, "b", bin, string(hostsB), engineB.home)
	c := preparePairedSide(t, "c", bin, `{"declared":true}`, engineC.home)
	b.address, c.address = freeLoopbackPort(t), freeLoopbackPort(t)
	// B pairs with C first: B's rules for A are then set after B's host
	// bindings, as a later pairing sets them.
	seedPairingNamed(t, b, c, "machine-c", "machine-b")
	seedPairing(t, a, b)
	c.start(t)
	b.start(t)
	a.start(t)
	b.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), "machine-c")
	})
	a.waitModel(t, func(s routerclient.ModelsSnapshot) bool {
		return strings.Contains(fmt.Sprintf("%+v", s), pairedModel)
	})
	endpoint, err := runtimeRouterEndpoint(a.options)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := routerclient.NewRouterClient(listen.FrameClient{Endpoint: endpoint}).Hosts(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts.Hosts {
		if strings.Contains(h.Host, "machine-c") || h.Domain == "machine-c" || strings.Contains(h.Host, "online") || h.Hosted && h.Host != "machine-b" {
			t.Fatalf("A reads a server of B's that is not B's own: %+v", h)
		}
	}
	reply := pairedTurn(t, a.pairedChat(t), []wire.ChatMessage{{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "hello"}}}})
	if reply.Result.Outcome != wire.ChatResultOutcomeCompleted {
		t.Fatalf("answer: %+v", reply.Result)
	}
	if got := takeLongChatReceived(t, engineB.base); len(got) != 1 {
		t.Fatalf("B's own server received %+v", got)
	}
	if got := takeLongChatReceived(t, engineC.base); len(got) != 0 {
		t.Fatalf("C's server received %+v", got)
	}
	if got := takeLongChatReceived(t, online.base); len(got) != 0 {
		t.Fatalf("the online service received %+v", got)
	}
}

// useSidePairingKeyStore opens the secure store the side's runtime keeps its
// pairing key in, as that runtime's credentials composition opens it, and
// names it for the side's state folder until the test ends.
func useSidePairingKeyStore(t *testing.T, options runtimeFlags, root string) {
	t.Helper()
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	backend, release, err := credentials.OpenPlatformStore(filepath.Join(root, "credentials"), namespace, account.Uid, func(error) {})
	if err != nil || backend == nil {
		t.Fatalf("the side's secure store: %v", err)
	}
	t.Cleanup(release)
	usePairingKeyStore(t, root, &pairingKeyStoreRef{store: backendPairingKeys{backend: backend, prefix: pairingKeyPrefix(namespace, account.Uid)}})
}
