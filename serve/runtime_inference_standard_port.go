package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// The standard-port setting (inference ruling 39, GATEWAY-OLLAMA-SURFACE):
// the person's switch that also answers the /api routes on their standard
// port, and the browser extension origins the /api routes answer.
const (
	// inferenceStandardPortFile keeps the setting beside gateway.json in
	// <state>/inference. An absent file keeps the port closed and admits no
	// extension.
	inferenceStandardPortFile = "ollama.json"
	// maxExtensionOrigins bounds the list, as SetOllama's argument is bound.
	maxExtensionOrigins = 16
)

// standardPortAddress is where the standard-port window listens: the /api
// protocol's default address, which its clients look for. The window holds
// the port on [::1] as well, where clients of localhost also look. Tests on a host where something
// already listens there choose another port.
var standardPortAddress = "127.0.0.1:11434"

// standardPortSetting is the persisted standard-port setting.
type standardPortSetting struct {
	StandardPort     bool     `json:"standard_port"`
	ExtensionOrigins []string `json:"extension_origins,omitempty"`
}

// standardPortControl holds the standard-port window of a running runtime and the
// extension origins every window's /api routes read. It owns the standard
// window's listener; the runtime stops it when the inference service stops.
type standardPortControl struct {
	mu       sync.Mutex
	path     string
	open     func(address string) (*gateway.Window, error)
	report   func(error)
	window   *gatewayWindow
	why      string
	changing chan struct{}
	stopDone chan struct{}
	// changed runs after the standard window opened or closed: the router
	// reads its built-in host at that address again.
	changed func()
	changes sync.WaitGroup
	// origins is the setting's extension origins, read by each window per
	// request; held is the exact standard window for the router's self check.
	origins atomic.Pointer[[]string]
	held    atomic.Pointer[gatewayWindow]
}

// extensionOrigins is the origins the person added, for the windows.
func (c *standardPortControl) extensionOrigins() []string {
	if c == nil {
		return nil
	}
	if origins := c.origins.Load(); origins != nil {
		return *origins
	}
	return nil
}

// heldAddress is the standard window's address while OA holds it, else empty.
func (c *standardPortControl) heldAddress() string {
	if c == nil {
		return ""
	}
	if held := c.held.Load(); held != nil && !held.finished() {
		return held.instance.Addr().String()
	}
	return ""
}

// self reports whether base, a local server's address, is the standard
// window OA holds: 127.0.0.1, [::1] or localhost at the held port.
func (c *standardPortControl) self(base string) bool {
	held := c.heldAddress()
	if held == "" {
		return false
	}
	_, port, err := net.SplitHostPort(held)
	if err != nil {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Port() != port {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

// readSetting reads the setting and its revision, the digest of its bytes.
// An origin that is not exactly one extension origin is dropped and logged:
// the windows admit only extension origins.
func (c *standardPortControl) readSetting() (standardPortSetting, string, error) {
	raw, err := os.ReadFile(c.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return standardPortSetting{}, "", err
	}
	sum := sha256.Sum256(raw)
	revision := "ollama-v1:" + hex.EncodeToString(sum[:12])
	var setting standardPortSetting
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &setting); err != nil {
			return standardPortSetting{}, revision, fmt.Errorf("inference: %s: %w", c.path, err)
		}
	}
	kept := setting.ExtensionOrigins[:0]
	for _, origin := range setting.ExtensionOrigins {
		if gateway.IsExtensionOrigin(origin) && !slices.Contains(kept, origin) && len(kept) < maxExtensionOrigins {
			kept = append(kept, origin)
			continue
		}
		c.report(fmt.Errorf("inference: %s: extension origin %q dropped: not one chrome-extension://<id> or moz-extension://<uuid>", c.path, origin))
	}
	setting.ExtensionOrigins = slices.Clip(kept)
	return setting, revision, nil
}

// publish makes setting's origins the ones every window reads.
func (c *standardPortControl) publish(setting standardPortSetting) {
	origins := slices.Clone(setting.ExtensionOrigins)
	c.origins.Store(&origins)
}

// beginChange admits one settings change or startup and serializes it against
// other changes. A waiting caller owns no settings work.
func (c *standardPortControl) beginChange(ctx context.Context) bool {
	for {
		c.mu.Lock()
		if c.stopDone != nil || ctx.Err() != nil {
			c.mu.Unlock()
			return false
		}
		waiting := c.changing
		if waiting == nil {
			c.changing = make(chan struct{})
			c.mu.Unlock()
			return true
		}
		c.mu.Unlock()
		select {
		case <-waiting:
		case <-ctx.Done():
			return false
		}
	}
}

func (c *standardPortControl) endChange() {
	c.mu.Lock()
	close(c.changing)
	c.changing = nil
	c.mu.Unlock()
}

// apply changes the listener for an admitted settings change or startup.
func (c *standardPortControl) apply(on bool) (string, error) {
	c.mu.Lock()
	current := c.window
	wasListening := current != nil && !current.finished() && current.listening
	if current != nil && (!on || !wasListening || current.instance.Addr().String() != standardPortAddress) {
		c.mu.Unlock()
		c.closeWindow()
		c.mu.Lock()
	}
	defer func() {
		listening := c.window != nil && !c.window.finished() && c.window.listening
		c.mu.Unlock()
		// The change reservation remains held until this work is counted.
		// Stop seals new reservations and joins the admitted one before Wait.
		if listening != wasListening && c.changed != nil {
			c.changes.Go(c.changed)
		}
	}()
	c.why = ""
	if !on {
		return "", nil
	}
	if c.stopDone != nil {
		return "", errors.New("the inference service has stopped")
	}
	if c.window != nil {
		return "", nil
	}
	window, err := c.open(standardPortAddress)
	if err != nil {
		c.why = "listen:" + err.Error()
		return c.why, err
	}
	next := &gatewayWindow{instance: window, served: make(chan struct{}), listening: true, checking: true}
	c.window = next
	c.held.Store(next)
	go func() {
		next.serveErr = window.Serve(context.Background())
		close(next.served)
	}()
	return "", nil
}

// closeWindow runs under the exclusive change or stop ownership. The router
// sees the held listener until Close releases it. Checked passes can still
// find that window until its handlers finish.
func (c *standardPortControl) closeWindow() {
	c.mu.Lock()
	current := c.window
	c.mu.Unlock()
	if current == nil {
		return
	}
	closeErr := current.instance.Close()
	c.mu.Lock()
	current.listening = false
	c.held.CompareAndSwap(current, nil)
	c.mu.Unlock()
	<-current.served
	c.mu.Lock()
	current.checking = false
	c.mu.Unlock()
	current.checks.Wait()
	c.mu.Lock()
	if c.window == current {
		c.window = nil
	}
	c.mu.Unlock()
	for _, err := range []error{closeErr, current.serveErr} {
		if err != nil {
			c.report(err)
		}
	}
}

func (c *standardPortControl) recheck(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	current := c.window
	if current == nil || !current.checking || current.finished() {
		c.mu.Unlock()
		return nil
	}
	current.checks.Add(1)
	c.mu.Unlock()
	defer current.checks.Done()
	return current.instance.Recheck(ctx)
}

// start applies the persisted setting. A failure to listen is reported and
// read back through operator@1.
func (c *standardPortControl) start() {
	if c == nil || !c.beginChange(context.Background()) {
		return
	}
	defer c.endChange()
	c.mu.Lock()
	setting, _, err := c.readSetting()
	if err != nil {
		c.why = "setting:" + err.Error()
		c.mu.Unlock()
		c.report(err)
		return
	}
	c.publish(setting)
	c.mu.Unlock()
	if !setting.StandardPort {
		return
	}
	if _, err := c.apply(true); err != nil {
		c.report(fmt.Errorf("runtime: standard port: %w", err))
	}
}

// stop closes the standard window for good.
func (c *standardPortControl) stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if done := c.stopDone; done != nil {
		c.mu.Unlock()
		<-done
		return
	}
	done := make(chan struct{})
	c.stopDone = done
	changing := c.changing
	c.mu.Unlock()
	if changing != nil {
		<-changing
	}
	c.closeWindow()
	c.changes.Wait()
	close(done)
}

// portFree reports whether nothing listens on the standard address's port
// at 127.0.0.1 or [::1]: no connection is accepted at either and this
// process can bind both. A machine without IPv6 loopback counts 127.0.0.1
// alone. Callers hold c.mu and do not hold the port.
func portFree(address string) bool {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	for _, probe := range []struct{ network, address string }{{"tcp4", address}, {"tcp6", net.JoinHostPort("::1", port)}} {
		if conn, err := net.DialTimeout(probe.network, probe.address, 300*time.Millisecond); err == nil {
			//unchecked: a probe connection closed at once; it carried no data
			conn.Close()
			return false
		}
		l, err := net.Listen(probe.network, probe.address)
		if err != nil {
			if probe.network == "tcp6" && !ipv6Loopback() {
				continue
			}
			return false
		}
		//unchecked: a probe listener closed at once; it accepted nothing
		l.Close()
	}
	return true
}

// ipv6Loopback reports whether this machine can bind IPv6 loopback at all.
func ipv6Loopback() bool {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	//unchecked: a probe listener closed at once; it accepted nothing
	l.Close()
	return true
}

// portState is the standard-port read's answer.
type portState = iwire.OllamaState

// refusedPort is the standard-port answer that carries only outcome.
func refusedPort(outcome iwire.ListOutcome) portState {
	return portState{Outcome: outcome, ExtensionOrigins: []string{}}
}

// Ollama reads the standard-port setting and the port now.
func (o *inferenceOperator) Ollama(ctx context.Context, caller inference.Subject) portState {
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return refusedPort(inferenceListRefusal(word))
	}
	return o.standardPortState(true)
}

// standardPortState is the standard-port answer for a permitted caller. probe
// asks whether the standard port is free while OA does not hold it; without
// it PortFree stays false.
func (o *inferenceOperator) standardPortState(probe bool) portState {
	c := o.standardPort
	if c == nil {
		return refusedPort(iwire.ListOutcomeUnavailable)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	setting, revision, err := c.readSetting()
	why := c.why
	if err != nil {
		o.report(err)
		// A damaged setting reads as the defaults at its revision, which
		// SetOllama replaces, and the windows stop admitting extensions. An
		// unreadable file has no revision to replace.
		if revision == "" {
			return refusedPort(iwire.ListOutcomeUnavailable)
		}
		setting, why = standardPortSetting{}, "setting:"+err.Error()
		c.publish(setting)
	}
	state := portState{Outcome: iwire.ListOutcomePage, Revision: revision, StandardPort: setting.StandardPort,
		ExtensionOrigins: append([]string{}, setting.ExtensionOrigins...), Why: bounded(why, 1024)}
	if current := c.window; current != nil {
		if current.finished() {
			if current.serveErr != nil && state.Why == "" {
				state.Why = bounded("listen:"+current.serveErr.Error(), 1024)
			}
		} else {
			state.Listening = current.listening
		}
	}
	if !state.Listening && probe {
		state.PortFree = portFree(standardPortAddress)
	}
	return state
}

// bounded is s cut to at most n bytes on a rune boundary, for a field the
// wire bounds.
func bounded(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// SetOllama writes the standard-port setting at its revision and applies it
// to the running runtime before replying.
func (o *inferenceOperator) SetOllama(ctx context.Context, caller inference.Subject, expected string, standardPort bool, origins []string) iwire.OllamaChange {
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return iwire.OllamaChange{Outcome: inferenceEditRefusal(word)}
	}
	kept := []string{}
	for _, origin := range origins {
		if !gateway.IsExtensionOrigin(origin) {
			return iwire.OllamaChange{Outcome: iwire.EditOutcomeInvalid, Reason: "extension_origins"}
		}
		if !slices.Contains(kept, origin) {
			kept = append(kept, origin)
		}
	}
	if len(kept) > maxExtensionOrigins {
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeInvalid, Reason: "extension_origins"}
	}
	c := o.standardPort
	if c == nil {
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if !c.beginChange(ctx) {
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	defer c.endChange()
	// Ollama answers differently after a written setting, whether or not
	// the port is then held.
	defer o.operatorChanged()
	setting := standardPortSetting{StandardPort: standardPort, ExtensionOrigins: kept}
	change := c.saveSetting(expected, setting, o.report)
	if change.Outcome != iwire.EditOutcomeApplied {
		return change
	}
	if why, err := c.apply(standardPort); err != nil {
		o.report(fmt.Errorf("runtime: standard port: %w", err))
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeUnavailable, Reason: bounded(why, 1024)}
	}
	return change
}

// saveSetting and the malformed-state read fallback serialize origin
// publication. Listener retirement never holds this lock.
func (c *standardPortControl) saveSetting(expected string, setting standardPortSetting, report func(error)) iwire.OllamaChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	// An unreadable setting is replaced at its listed revision.
	_, revision, err := c.readSetting()
	if err != nil {
		report(err)
	}
	if expected != revision {
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeConflict, Revision: revision, Reason: "revision"}
	}
	if err := writeAtomically(c.path, setting); err != nil {
		report(err)
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	if _, revision, err = c.readSetting(); err != nil {
		report(err)
		return iwire.OllamaChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	c.publish(setting)
	return iwire.OllamaChange{Outcome: iwire.EditOutcomeApplied, Revision: revision}
}
