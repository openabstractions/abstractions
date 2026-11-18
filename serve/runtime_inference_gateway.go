package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// gatewayAddress accepts an empty value (the window stays closed) or
// 127.0.0.1:<port>. The window listens on that port at 127.0.0.1 and [::1]
// and on no other address.
func gatewayAddress(address string) error {
	if address == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(address)
	if n, perr := strconv.Atoi(port); err != nil || host != "127.0.0.1" || perr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("runtime: --gateway %q must be 127.0.0.1:<port>; the inference gateway window listens on loopback only", address)
	}
	return nil
}

// gatewayQuestionWait is how long the window holds a chat call for its
// first-use questions; tests shorten it.
var gatewayQuestionWait = gateway.DefaultQuestionWait

// openGateway opens the window over the composed provider. Keys are verified
// against the holder, decisions and records are the provider's own, and a
// window refusal before admission is recorded through record. apiOnly
// opens the standard-port window, which answers the /api routes alone. Every
// window's /api routes admit the extension origins the person added.
func openGateway(address string, r *runtimeInference, record func(inference.Record), report func(error), apiOnly bool) (*gateway.Window, error) {
	// An endpoint that cannot attribute callers must stay closed.
	limits := identity.LoopbackCeiling()
	if !limits.Bindable {
		return nil, fmt.Errorf("%w: %s", identity.ErrNoBinding, limits.Binding)
	}
	if err := limits.CanEver(gateway.PeerNeed); err != nil {
		return nil, err
	}
	o := r.operator
	cfg := gateway.Config{Chat: r.provider, Requests: r.provider.Requests(), Account: o.credentials.owner, Keys: o.verifyKey, StoreContent: r.content.write, ReadContent: r.content.read, StageInput: r.content.inputStager(),
		Models: o.windowModels, OpenAIModels: o.openAIWindowModels,
		Record: record, OnError: report, QuestionWait: gatewayQuestionWait,
		APIOnly: apiOnly, ExtensionOrigins: r.standardPort.extensionOrigins,
		// A machine without IPv6 loopback is served on 127.0.0.1 alone,
		// with this one line.
		Log: func(line string) { runtimeWarning("runtime: " + line) },
		// Draw gateway summaries from the last published Router readings.
		Families: func(context.Context) []router.Family {
			families, _ := o.router.CommittedModels()
			return families
		},
		Hosts: func(context.Context) []router.HostState {
			hosts, _, _, _, _ := o.router.CommittedResidency()
			return hosts
		}}
	// A chat call refused for want of a first-use answer waits for it
	// (INF-W10).
	if rights := o.credentials.runtimeRights; rights != nil && rights.awaitQuestions != nil {
		cfg.Await = func(ctx context.Context, s inference.Subject, ids []string) bool {
			return rights.awaitQuestions(ctx, rwire.Subject{Account: s.Account, Program: s.Program}, ids)
		}
		if rights.pendingQuestions != nil {
			cfg.Pending = func(ctx context.Context, s inference.Subject, ids []string) []string {
				pending, err := rights.pendingJobQuestions(ctx, s, ids)
				if err != nil {
					report(err)
					return nil
				}
				return pending
			}
		}
	}
	window, err := gateway.Listen(address, cfg)
	if err != nil {
		return nil, err
	}
	if apiOnly {
		runtimeDiagnostic(logstore.LevelInfo, fmt.Sprintf("runtime: Ollama's API on its standard address http://%s and http://localhost:%d", window.Addr(), window.Addr().(*net.TCPAddr).Port))
		return window, nil
	}
	runtimeDiagnostic(logstore.LevelInfo, fmt.Sprintf("runtime: inference gateway window on http://%s/v1 (OpenAI), http://%s (Anthropic) and http://%s (Ollama), and at localhost:%d", window.Addr(), window.Addr(), window.Addr(), window.Addr().(*net.TCPAddr).Port))
	return window, nil
}

// verifyKey resolves a presented key to its record, verifies it against the
// platform store, and requires the bound program the key was issued to. Any
// other non-empty key is a placeholder (INF-W4): desktop clients refuse an
// empty key field, and the window already bound the program from its
// connection. Its grant spends under each hosted server's declared
// credential, which the program's own rules decide (INF-W5).
func (o *inferenceOperator) verifyKey(_ context.Context, subject inference.Subject, key string) (gateway.Grant, string) {
	if key == "" {
		return gateway.Grant{}, gateway.KeyUnknown
	}
	name, ok := localKeyName(key)
	if !ok {
		// A key in the minted spelling that does not parse is a damaged local
		// key, never a placeholder.
		if strings.HasPrefix(key, localKeyPrefix) {
			return gateway.Grant{}, gateway.KeyUnknown
		}
		return gateway.Grant{Declared: true}, gateway.KeyVerified
	}
	o.keysMu.Lock()
	record, found := o.keys.byName(name)
	o.keysMu.Unlock()
	if !found {
		return gateway.Grant{}, gateway.KeyUnknown
	}
	switch o.credentials.holder.VerifyLocalKey(o.credentials.owner, name, []byte(key)) {
	case "verified":
	case "revoked", "expired", "lost":
		return gateway.Grant{}, gateway.KeyRevoked
	case "unavailable":
		return gateway.Grant{}, gateway.KeyUnavailable
	default:
		return gateway.Grant{}, gateway.KeyUnknown
	}
	if subject.Account != o.credentials.owner || !oasetup.SamePrograms(record.Program, subject.Program) {
		return gateway.Grant{}, gateway.KeyWrongProgram
	}
	return gateway.Grant{Credential: record.Credential}, gateway.KeyVerified
}

// openAIWindowModels lists servable names under INF-W5. A quiet decision
// honors a live Block on the host. Chat decides use and may ask on first use.
func (o *inferenceOperator) openAIWindowModels(ctx context.Context, subject inference.Subject) ([]string, error) {
	rights := o.credentials.runtimeRights
	caller := rwire.Subject{Account: subject.Account, Program: subject.Program}
	return o.windowModelNames(ctx, func(host string) bool {
		decision := rights.decide(ctx, caller, inference.ActionComplete, inference.ResourceHost(host))
		return enforce.PermittedOrNotGranted(decision.Outcome)
	})
}

// windowModels keeps the INF-W12 list for the routes that also expose
// model facts. It lists granted hosts and askable credential-backed hosts.
func (o *inferenceOperator) windowModels(ctx context.Context, subject inference.Subject) ([]string, error) {
	rights := o.credentials.runtimeRights
	caller := rwire.Subject{Account: subject.Account, Program: subject.Program}
	askable := map[string]bool{}
	if rights.firstUse != nil {
		for _, h := range o.router.Hosts() {
			if h.Hosted && h.Credential != "" {
				askable[h.Name] = true
			}
		}
	}
	return o.windowModelNames(ctx, func(host string) bool {
		decision := rights.decide(ctx, caller, inference.ActionComplete, inference.ResourceHost(host))
		return decision.Outcome == rwire.DecisionOutcomePermitted ||
			askable[host] && enforce.PermittedOrNotGranted(decision.Outcome)
	})
}

// windowModelNames lists the servable names of the hosts listHost allows.
// A list that cannot be read whole by ctx's end is an error, never an
// empty list.
func (o *inferenceOperator) windowModelNames(ctx context.Context, listHost func(string) bool) ([]string, error) {
	// Each host is decided once per call; a host the store read declares is
	// decided when it first appears.
	decided := map[string]bool{}
	permittedHosts := func() map[string]bool {
		permitted := map[string]bool{}
		for _, h := range o.router.Hosts() {
			if !h.Servable() {
				continue
			}
			allowed, known := decided[h.Name]
			if !known {
				allowed = listHost(h.Name)
				decided[h.Name] = allowed
			}
			if allowed {
				permitted[h.Name] = true
			}
		}
		return permitted
	}
	// A caller allowed to list no host reads no source. Whenever no host is
	// permitted, the caller is decided for the runtime's standing model host
	// by name.
	if len(permittedHosts()) == 0 {
		allowed, known := decided[modelHostName]
		if !known {
			allowed = listHost(modelHostName)
			decided[modelHostName] = allowed
		}
		if !allowed {
			return nil, nil
		}
	}
	// The router's list gate waits for running refreshes and edits; the
	// read joins a running host reading and reads a host again only when its
	// last reading is older than the router's reading bound.
	families, _, err := o.router.ModelsContext(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("model list: %w", err)
	}
	permitted := permittedHosts()
	if len(permitted) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var names []string
	for _, family := range families {
		for _, alias := range family.Names {
			if !alias.Servable || seen[alias.Name] {
				continue
			}
			if permitted[alias.Host] {
				seen[alias.Name] = true
				names = append(names, alias.Name)
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

// Files and defaults of the persisted gateway window setting.
const (
	// inferenceGatewayFile keeps the setting beside hosts.json in
	// <state>/inference. An absent file keeps the window closed.
	inferenceGatewayFile = "gateway.json"
	// defaultGatewayAddress is where the window opens when the setting names
	// no address.
	defaultGatewayAddress = "127.0.0.1:8793"
)

// gatewaySetting is the persisted window setting. The installed hosts start
// serve runtime with fixed arguments, and this file is how an installed
// runtime opens the window.
type gatewaySetting struct {
	Open    bool   `json:"open"`
	Address string `json:"address,omitempty"`
}

// gatewayControl opens and closes the window of a running runtime. It owns the
// window's listener; the runtime stops it when the inference service stops.
type gatewayControl struct {
	mu       sync.Mutex
	path     string
	open     func(address string) (*gateway.Window, error)
	report   func(error)
	window   *gatewayWindow
	why      string
	changing chan struct{}
	stopDone chan struct{}
}

type gatewayWindow struct {
	instance  *gateway.Window
	served    chan struct{}
	serveErr  error // final before served closes
	listening bool
	checking  bool
	checks    sync.WaitGroup
}

func (w *gatewayWindow) finished() bool {
	select {
	case <-w.served:
		return true
	default:
		return false
	}
}

// boundAddress reads the existing listener owner; an unopened window has no
// address. The ready callback never substitutes its requested :0 spelling.
func (g *gatewayControl) boundAddress() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.window == nil || !g.window.listening || g.window.finished() {
		return ""
	}
	return g.window.instance.Addr().String()
}

// readSetting reads the setting and its revision, the digest of its bytes.
func (g *gatewayControl) readSetting() (gatewaySetting, string, error) {
	raw, err := os.ReadFile(g.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return gatewaySetting{}, "", err
	}
	sum := sha256.Sum256(raw)
	revision := "gateway-v1:" + hex.EncodeToString(sum[:12])
	var setting gatewaySetting
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &setting); err != nil {
			return gatewaySetting{}, revision, fmt.Errorf("inference: %s: %w", g.path, err)
		}
		if err := gatewayAddress(setting.Address); err != nil {
			return gatewaySetting{}, revision, fmt.Errorf("inference: %s: %w", g.path, err)
		}
	}
	return setting, revision, nil
}

// beginChange admits one settings change or startup and serializes it against
// other changes. A waiting caller owns no settings work.
func (g *gatewayControl) beginChange(ctx context.Context) bool {
	for {
		g.mu.Lock()
		if g.stopDone != nil || ctx.Err() != nil {
			g.mu.Unlock()
			return false
		}
		waiting := g.changing
		if waiting == nil {
			g.changing = make(chan struct{})
			g.mu.Unlock()
			return true
		}
		g.mu.Unlock()
		select {
		case <-waiting:
		case <-ctx.Done():
			return false
		}
	}
}

func (g *gatewayControl) endChange() {
	g.mu.Lock()
	close(g.changing)
	g.changing = nil
	g.mu.Unlock()
}

// apply changes the listener for an admitted settings change or startup.
func (g *gatewayControl) apply(open bool, address string) (string, error) {
	g.mu.Lock()
	current := g.window
	if current != nil && (!open || current.finished() || current.instance.Addr().String() != address) {
		g.mu.Unlock()
		g.closeWindow()
		g.mu.Lock()
	}
	defer g.mu.Unlock()
	g.why = ""
	if !open {
		return "", nil
	}
	if g.stopDone != nil {
		return "", errors.New("the inference service has stopped")
	}
	if g.window != nil {
		return "", nil
	}
	window, err := g.open(address)
	if err != nil {
		g.why = "listen:" + err.Error()
		return g.why, err
	}
	next := &gatewayWindow{instance: window, served: make(chan struct{}), listening: true, checking: true}
	g.window = next
	go func() {
		next.serveErr = window.Serve(context.Background())
		close(next.served)
	}()
	return "", nil
}

// closeWindow runs under the exclusive change or stop ownership. It keeps
// the same window available to rechecks until its handlers have ended, then
// joins the rechecks admitted on that window before releasing it.
func (g *gatewayControl) closeWindow() {
	g.mu.Lock()
	current := g.window
	g.mu.Unlock()
	if current == nil {
		return
	}
	closeErr := current.instance.Close()
	g.mu.Lock()
	current.listening = false
	g.mu.Unlock()
	<-current.served
	g.mu.Lock()
	current.checking = false
	g.mu.Unlock()
	current.checks.Wait()
	g.mu.Lock()
	if g.window == current {
		g.window = nil
	}
	g.mu.Unlock()
	for _, err := range []error{closeErr, current.serveErr} {
		if err != nil {
			g.report(err)
		}
	}
}

// start opens the window from the --gateway flag, which leaves the setting
// unchanged and fails composition when it cannot listen, or else from the
// setting, whose failure is reported and read back through Gateway. A
// runtime without the control (engine check's own) opens none.
func (g *gatewayControl) start(flag string) error {
	if g == nil {
		if flag != "" {
			return errors.New("this runtime opens no gateway window")
		}
		return nil
	}
	if !g.beginChange(context.Background()) {
		return errors.New("the inference service has stopped")
	}
	defer g.endChange()
	if flag != "" {
		_, err := g.apply(true, flag)
		return err
	}
	setting, _, err := g.readSetting()
	if err != nil {
		g.mu.Lock()
		g.why = "setting:" + err.Error()
		g.mu.Unlock()
		g.report(err)
		return nil
	}
	if !setting.Open {
		return nil
	}
	address := setting.Address
	if address == "" {
		address = defaultGatewayAddress
	}
	if _, err := g.apply(true, address); err != nil {
		g.report(fmt.Errorf("runtime: inference gateway window: %w", err))
	}
	return nil
}

// recheck has the open window check its realtime sessions again and returns
// once each one that lost its authority has closed (INF-W8).
func (g *gatewayControl) recheck(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	current := g.window
	if current == nil || !current.checking || current.finished() {
		g.mu.Unlock()
		return nil
	}
	current.checks.Add(1)
	g.mu.Unlock()
	defer current.checks.Done()
	return current.instance.Recheck(ctx)
}

// stop closes the window for good.
func (g *gatewayControl) stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if done := g.stopDone; done != nil {
		g.mu.Unlock()
		<-done
		return
	}
	done := make(chan struct{})
	g.stopDone = done
	changing := g.changing
	g.mu.Unlock()
	if changing != nil {
		<-changing
	}
	g.closeWindow()
	close(done)
}

// Gateway reads the window setting and whether the window listens.
func (o *inferenceOperator) Gateway(ctx context.Context, caller inference.Subject) iwire.GatewayState {
	refused := func(outcome iwire.ListOutcome) iwire.GatewayState { return iwire.GatewayState{Outcome: outcome} }
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return refused(inferenceListRefusal(word))
	}
	return o.gatewayState()
}

// gatewayState is Gateway's answer for a permitted caller.
func (o *inferenceOperator) gatewayState() iwire.GatewayState {
	refused := func(outcome iwire.ListOutcome) iwire.GatewayState { return iwire.GatewayState{Outcome: outcome} }
	g := o.gateway
	if g == nil {
		return refused(iwire.ListOutcomeUnavailable)
	}
	g.mu.Lock()
	setting, revision, err := g.readSetting()
	if err != nil {
		g.mu.Unlock()
		o.report(err)
		return refused(iwire.ListOutcomeUnavailable)
	}
	state := iwire.GatewayState{Outcome: iwire.ListOutcomePage, Revision: revision, Open: setting.Open, Address: setting.Address, Why: g.why}
	if current := g.window; current != nil {
		if current.finished() {
			if current.serveErr != nil && state.Why == "" {
				state.Why = "listen:" + current.serveErr.Error()
			}
		} else if current.listening {
			state.Listening, state.ListeningAddress = true, current.instance.Addr().String()
		}
	}
	g.mu.Unlock()
	return state
}

// SetGateway writes the window setting at its revision and applies it to the
// running runtime before replying.
func (o *inferenceOperator) SetGateway(ctx context.Context, caller inference.Subject, expected string, open bool, address string) iwire.GatewayChange {
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return iwire.GatewayChange{Outcome: inferenceEditRefusal(word)}
	}
	if gatewayAddress(address) != nil {
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeInvalid, Reason: "address"}
	}
	if open && !o.gatewayAlreadyOpen(expected, address) {
		if reason := o.gatewayGate(ctx, caller, expected, address); reason != "" {
			return iwire.GatewayChange{Outcome: iwire.EditOutcomeForbidden, Reason: reason}
		}
	}
	g := o.gateway
	if g == nil {
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if !g.beginChange(ctx) {
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	defer g.endChange()
	// Gateway answers differently after a written setting, whether or not
	// the window then listens.
	defer o.operatorChanged()
	// An unreadable setting is replaced at its listed revision.
	setting, revision, err := g.readSetting()
	if err != nil {
		o.report(err)
	}
	if expected != revision {
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeConflict, Revision: revision, Reason: "revision"}
	}
	if address == "" {
		address = setting.Address
	}
	if address == "" && open {
		address = defaultGatewayAddress
	}
	if err := writeAtomically(g.path, gatewaySetting{Open: open, Address: address}); err != nil {
		o.report(err)
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if _, revision, err = g.readSetting(); err != nil {
		o.report(err)
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if why, err := g.apply(open, address); err != nil {
		o.report(fmt.Errorf("runtime: inference gateway window: %w", err))
		return iwire.GatewayChange{Outcome: iwire.EditOutcomeUnavailable, Reason: why}
	}
	return iwire.GatewayChange{Outcome: iwire.EditOutcomeApplied, Revision: revision}
}

// gatewayGate holds opening the gateway for the operator gate: "" applies,
// otherwise the refusal reason, naming the pending question when one was
// raised.
// gatewayAlreadyOpen reports a setting that is open at address already at
// revision expected: opening it again changes nothing.
func (o *inferenceOperator) gatewayAlreadyOpen(expected, address string) bool {
	if o.gateway == nil {
		return false
	}
	setting, revision, err := o.gateway.readSetting()
	if err != nil || !setting.Open || revision != expected {
		return false
	}
	current := setting.Address
	if current == "" {
		current = defaultGatewayAddress
	}
	return address == "" || address == current
}

func (o *inferenceOperator) gatewayGate(ctx context.Context, caller inference.Subject, expected, address string) string {
	if o.credentials == nil || o.credentials.runtimeRights == nil {
		return ""
	}
	changes := o.credentials.runtimeRights.operatorChanges()
	if changes == nil {
		return ""
	}
	shown := address
	if shown == "" {
		shown = defaultGatewayAddress
	}
	ok, question := changes.operatorGate(ctx, rights.BoundPeer(ctx), rwire.Subject{Account: caller.Account, Program: caller.Program}, gatedCall{
		contract: "abstraction.inference/operator@1", method: "SetGateway", request: []byte(strconv.Quote(expected) + "\x00true\x00" + strconv.Quote(address)),
		words: "open the inference gateway on " + shown, action: inference.ActionHostManage, resource: "gateway:" + shown})
	switch {
	case ok:
		return ""
	case question != "":
		return "rights:person_only rights:question_pending:" + question
	}
	return "rights:person_only"
}
