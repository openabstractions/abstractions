package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/budget"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The connection calls every integration answers on its instance.
const (
	integrationConnectionUpdate = "connection.update"
	integrationConnectionRemove = "connection.remove"
)

// declaresConnection reports whether the app's kept manifest offers the
// connection calls: an integration with settings of its own in its app.
func (d *applicationDirectory) declaresConnection(ctx context.Context, name string) bool {
	if !d.lockRead(ctx) {
		return false
	}
	raw := d.v3.files[name].Raw
	d.mu.RUnlock()
	return applicationOffersCommand(raw, integrationConnectionUpdate)
}

// applicationOffersCommand reports whether the kept application manifest
// offers the command.
func applicationOffersCommand(raw []byte, command string) bool {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	if err != nil {
		return false
	}
	for _, c := range m.Offers.Commands {
		if c.Name == command {
			return true
		}
	}
	return false
}

// hostFacts is the integration's host entity: whether its app is installed
// and running, whether the app's settings start the helper, and why not.
type hostFacts struct {
	Version   string `json:"host_version"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Connected bool   `json:"connected"`
	Detail    string `json:"detail"`
	// Checked is false when the helper could not read the app's settings;
	// a helper that does not send it checked them.
	Checked *bool `json:"checked"`
}

// errHelperUnchecked is a helper's answer that it could not read its app's
// settings; its cause is in the helper's log.
var errHelperUnchecked = errors.New("the helper could not check its app's settings")

// connectApp writes the app's own settings through its integration and
// records the outcome for the app's row. An app whose manifest offers no
// connection calls is connected by its registration alone. A helper that
// does not start or answer keeps the last known connection and reads
// couldn't check. Every failure keeps its cause and writes one log line.
func (h *applicationsHost) connectApp(ctx context.Context, account, name string, by applications.ConnectedBy) error {
	// One connection change per app at a time: a Turn on and a discovery
	// pass's check of the same app follow each other.
	unlock := h.lockConnection(name)
	defer unlock()
	if h.stopping() {
		h.directory.connections.update(name, func(r *appConnection) { r.InProgress = false })
		return h.ctx.Err()
	}
	// A Turn off that took the lock first has taken the entry out; the
	// repair that waited for it writes nothing back.
	if h.directory.turnedOff(context.WithoutCancel(ctx), name) {
		h.directory.connections.update(name, func(r *appConnection) { r.InProgress = false })
		return errTurnedOffDuringRepair
	}
	// A caller without a deadline of its own is served until it closes,
	// the helper's host ends or the runtime stops.
	d := h.directory
	if !d.declaresConnection(ctx, name) {
		d.connections.update(name, func(r *appConnection) {
			*r = appConnection{Checked: true, Connected: true, UpdatedAt: time.Now(), By: by, HasBy: true, InstalledAt: r.InstalledAt}
		})
		return nil
	}
	d.connections.update(name, func(r *appConnection) { r.InProgress, r.Failure = true, "" })
	before, beforeErr := h.readHost(ctx, account, name)
	result, err := h.callConnection(ctx, account, name, integrationConnectionUpdate)
	if d.turnedOff(context.WithoutCancel(ctx), name) {
		// The person turned the app off while the repair ran: the row keeps
		// Turn off's state, and the removal that waits for this lock takes
		// the entry out.
		d.connections.update(name, func(r *appConnection) { r.InProgress = false })
		return errTurnedOffDuringRepair
	}
	if h.stopping() {
		// A stop is no answer of the app: the record keeps its last check
		// and the next start's check connects the app.
		d.connections.update(name, func(r *appConnection) { r.InProgress = false })
		return h.ctx.Err()
	}
	if err != nil {
		slog.Warn("applications: could not reach its integration to connect", "app", name, "error", err)
		d.connections.update(name, func(r *appConnection) {
			r.InProgress, r.Checked, r.CheckReason = false, false, "Its OpenAbstractions helper did not answer."
		})
		h.awaitAnswer(name)
		return err
	}
	if result.Outcome != appmodel.CommandOutcomeApplied {
		cause := connectionFailure(d.connectionTitle(ctx, name), result.Reason)
		slog.Warn("applications: connecting failed", "app", name, "reason", result.Reason)
		d.connections.update(name, func(r *appConnection) { r.InProgress, r.Failure = false, cause })
		return errors.New(cause)
	}
	after, err := h.readHost(ctx, account, name)
	if h.stopping() {
		d.connections.update(name, func(r *appConnection) { r.InProgress = false })
		return h.ctx.Err()
	}
	now := time.Now()
	d.connections.update(name, func(r *appConnection) {
		r.InProgress, r.Failure, r.UpdatedAt, r.By, r.HasBy = false, "", now, by, true
		r.RunningAtUpd = beforeErr == nil && before.Running
		if err != nil {
			r.Checked, r.Connected = false, true
			r.CheckReason, r.Unread = uncheckedReason(name, err)
			return
		}
		r.apply(after)
		if !after.Connected {
			r.Failure = after.Detail
		}
	})
	if err != nil {
		h.awaitAnswer(name)
	} else {
		h.answered(name)
	}
	if err == nil && !after.Connected {
		slog.Warn("applications: its settings still do not start the helper after connecting", "app", name, "detail", after.Detail)
		return errors.New(after.Detail)
	}
	return nil
}

// checkApp reads whether the app's settings still start its helper and
// repairs them once when they do not. A check without an answer keeps the
// last known connection, and the next discovery pass checks again.
func (h *applicationsHost) checkApp(ctx context.Context, account, name string) {
	// Nobody waits on the start check; it has the budget of one start, one
	// read and one repair. The wait for an installer's end outlives it and
	// runs on the runtime's own context.
	runtimeCtx := ctx
	ctx, cancel := budget.Within(ctx, startCheckBudget, startCheckBudget)
	defer cancel()
	checkBudget(ctx)
	defer func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			slog.Warn("applications: the start check ran out of its budget", "app", name, "step", currentCheckStep(ctx), "budget", startCheckBudget)
		}
	}()
	d := h.directory
	// A running repair writes the row at its end; a check meanwhile reads
	// nothing and writes nothing.
	if h.repairing(name) {
		slog.Info("applications: the start check leaves a running repair alone", "app", name)
		h.forgetCheck(name)
		return
	}
	checkStep(ctx, "read whether the app is on")
	if !d.declaresConnection(ctx, name) || d.turnedOff(ctx, name) {
		return
	}
	on, err := d.agentOn(ctx, name)
	if err != nil {
		// The enrollments did not read: the app's row and settings stay as
		// they are, and the next check reads again.
		slog.Warn("applications: the start check leaves an app's settings alone: its enrollment did not read", "app", name, "error", err)
		h.forgetCheck(name)
		return
	}
	if !on {
		// An agent app that is not enrolled in this account is not on: its
		// install named another account or none. Turn on or the question at
		// first use turns it on; the check leaves its settings alone.
		slog.Warn("applications: the start check leaves an app's settings alone: it is not turned on in this account", "app", name)
		return
	}
	before := h.helperFile(ctx, name)
	checkStep(ctx, "start the helper and read the app's settings")
	facts, err := h.readHost(ctx, account, name)
	if err != nil {
		slog.Warn("applications: the start check got no answer", "app", name, "error", err)
		h.forgetCheck(name)
		d.connections.update(name, func(r *appConnection) {
			r.Checked = false
			r.CheckReason, r.Unread = uncheckedReason(name, err)
			if !r.HasBy {
				r.Connected = true
			}
		})
		h.awaitAnswer(name)
		h.checkAgainAfter(runtimeCtx, name, before)
		return
	}
	h.answered(name)
	if !facts.Installed || facts.Connected {
		d.connections.update(name, func(r *appConnection) { r.apply(facts) })
		if facts.Installed {
			h.retirePlacedCopy(ctx, name)
		}
		return
	}
	// An uninstall takes the app's entry out before Windows Installer
	// removes the helper's folder. While a transaction runs the settings
	// stay as they are, and the pass after its end checks again.
	if d.integrationUpdateWaiting(name) {
		// One wait per app: its end asks for the next check.
		h.forgetCheck(name)
		return
	}
	if decision := integrationRemovalCheck(runtimeCtx); decision.wait != nil || decision.cause != nil {
		log.Printf("applications: %s: its settings no longer start the helper; an installer transaction runs, so they stay as they are until it ends", name)
		h.forgetCheck(name)
		if decision.wait != nil {
			d.holdDuringInstallerTransaction(runtimeCtx, name, "", decision.wait)
		}
		return
	}
	log.Printf("applications: %s: its settings no longer start the helper (%s); repairing them", name, facts.Detail)
	var by applications.ConnectedBy = applications.ConnectedByTurnOn
	records, _ := d.connections.read()
	if r, ok := records[name]; ok && r.HasBy {
		by = r.By
	}
	// The repair outlives the check's budget: a cut would cut the helper's
	// work and write a false row. It lasts the helper's declared readiness
	// deadline, its row reads in progress, and its own end writes the
	// answer. A check that meets a running repair leaves it and the row
	// alone.
	if !h.startRepair(name) {
		slog.Info("applications: the start check leaves a running repair alone", "app", name)
		h.forgetCheck(name)
		return
	}
	repairCtx, endRepair := h.repairWithin(runtimeCtx, ctx, name)
	defer endRepair()
	checkStep(ctx, "repair the app's settings")
	err = h.connectApp(repairCtx, account, name, by)
	h.endRepair(name)
	if ctx.Err() != nil {
		// The steps after a repair that outlasted the budget run within the
		// repair's own deadline.
		ctx = repairCtx
	}
	if errors.Is(err, errTurnedOffDuringRepair) {
		h.forgetCheck(name)
		return
	}
	if err != nil {
		// The settings keep starting what they started; the next discovery
		// pass tries the repair again.
		log.Printf("applications: %s: the repair did not finish; the next check tries it again: %v", name, err)
		h.forgetCheck(name)
		h.keepPlacedConnection(ctx, name, err)
		return
	}
	// The copy moves aside only once the settings read back start the
	// installed helper.
	checkStep(ctx, "read the repaired settings back")
	if after, err := h.readHost(ctx, account, name); err == nil && after.Installed && after.Connected {
		h.retirePlacedCopy(ctx, name)
	} else {
		h.forgetCheck(name)
		if err != nil {
			// The repair is written and its read-back got no answer within
			// this check's budget: the next check follows at once, with a
			// budget of its own, and the row takes its answer.
			h.checkAgainNow(name)
		}
	}
	if h.v3 != nil && h.v3.policy != nil && !d.turnedOff(context.WithoutCancel(ctx), name) {
		title := name
		if rows, _, err := d.connectionsSnapshot(ctx); err == nil {
			for _, row := range rows {
				if row.Application == name && row.Title != "" {
					title = row.Title
				}
			}
		}
		h.v3.policy.writeActivity("application.connection.repaired", connectedAgainLine(title), map[string]string{"app": name})
	}
}

// uncheckedReason is the second sentence of a row whose check got no
// facts. A helper that answered it could not read its app's settings has
// none and is marked unread: the row says only that it couldn't check, and the cause goes to the
// log.
func uncheckedReason(name string, err error) (string, bool) {
	if errors.Is(err, errHelperUnchecked) {
		slog.Warn("applications: the helper could not read its app's settings", "app", name)
		return "", true
	}
	return "Its OpenAbstractions helper did not answer.", false
}

// connectedAgainLine is the Activity line of a start check that repaired
// the settings of the app titled title.
func connectedAgainLine(title string) string {
	return "Connected " + title + " again. Its settings no longer started OpenAbstractions. To keep it off, turn it off on the Apps page."
}

// agentOn reports whether name is on in this account as far as message
// admission reads it: an app without an agent section is on, and an agent
// app is on while its registration enrollment exists.
func (d *applicationDirectory) agentOn(ctx context.Context, name string) (bool, error) {
	if !d.declaresAgentSection(ctx, name) {
		return true, nil
	}
	enrolled, err := d.readRegistrationEnrollments(ctx)
	if err != nil {
		return false, err
	}
	_, ok := enrolled[name]
	return ok, nil
}

// turnedOff reports whether the person turned the app off in this account.
// Unreadable removal records count as turned off, and the start check then
// leaves the app's settings alone.
func (d *applicationDirectory) turnedOff(ctx context.Context, name string) bool {
	if d.v3 == nil {
		return false
	}
	removals, err := d.v3.readRemovals(ctx)
	if err != nil {
		log.Printf("applications: %s: removal records unreadable; the start check leaves it alone: %v", name, err)
		return true
	}
	return slices.ContainsFunc(removals.Removals, func(r applicationRemoval) bool { return r.Application == name })
}

// apply records a host entity answer. Settings that start the helper end
// an earlier failure.
func (r *appConnection) apply(f hostFacts) {
	r.Checked, r.CheckReason, r.Unread = true, "", false
	if f.Connected {
		r.Failure = ""
	}
	r.Connected, r.Running, r.AppVersion, r.AppMissing = f.Connected, f.Running, f.Version, !f.Installed
}

// connectionFailure is the row's text for a failed connection of the app
// titled app: one plain sentence, and a second one for a cause the person
// can act on. The integration's reason word goes to the log alone.
func connectionFailure(app, reason string) string {
	line := "Couldn't update OpenAbstractions for " + app + "."
	switch reason {
	case "unsupported":
		return line + " " + app + "'s settings already start another program under the name OpenAbstractions, and that entry stays as it is."
	case "not_found":
		return line + " " + app + " is not installed."
	}
	return line
}

// connectionTitle is the app's name as the person knows it, from its
// registered title: "Editor" for "Editor integration". An app without a
// title keeps its registered name, with one log line.
func (d *applicationDirectory) connectionTitle(ctx context.Context, name string) string {
	if rows, _, err := d.connectionsSnapshot(ctx); err == nil {
		for _, row := range rows {
			if row.Application == name && row.Title != "" {
				return strings.TrimPrefix(strings.TrimSuffix(row.Title, " integration"), "OpenAbstractions for ")
			}
		}
	}
	slog.Warn("applications: an app's row has no title; its failure names its registered name", "app", name)
	return name
}

// callConnection calls one connection command on the integration's
// runtime-owned instance, started from its kept manifest when none runs.
func (h *applicationsHost) callConnection(ctx context.Context, account, name, tool string) (appmodel.CommandResult, error) {
	if h.integrationCalls != nil {
		return h.integrationCalls.command(ctx, name, tool)
	}
	_, s, authorize, err := h.connectionSession(ctx, account, name)
	if err != nil {
		return appmodel.CommandResult{}, err
	}
	call := appmodel.GatewayCall{Application: name, Instance: s.bindingValue().instance, Tool: tool, Arguments: appmodel.Raw([]byte(`{}`))}
	raw, err := s.call(ctx, &call, func(raw []byte) error { _, err := appmodel.DecodeCommandResult(raw); return err },
		func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
			return authorize(ctx)
		})
	if err != nil {
		return appmodel.CommandResult{}, err
	}
	result, err := appmodel.DecodeCommandResult(raw)
	if err != nil {
		return appmodel.CommandResult{}, err
	}
	return *result, nil
}

// startCheckBudget bounds the runtime's own start check of an app, which
// no caller waits on: the helper's start, one read and one repair. Tests
// shorten it.
var startCheckBudget = 30 * time.Second

// lockConnection holds name's connection changes until the returned unlock.
func (h *applicationsHost) lockConnection(name string) func() {
	m, _ := h.connectionLocks.LoadOrStore(name, new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// connectionSession is the integration's instance in the runtime's own
// desktop session, started from its kept manifest when none runs.
func (h *applicationsHost) connectionSession(ctx context.Context, account, name string) (*applicationV3Kept, *ownedApplicationSession, func(context.Context) error, error) {
	desktop, err := messageStartNativeSession()
	if err != nil {
		return nil, nil, nil, err
	}
	return h.connectionSessionOn(ctx, account, desktop, name)
}

// connectionSessionOn is connectionSession on desktop.
func (h *applicationsHost) connectionSessionOn(ctx context.Context, account, desktop, name string) (*applicationV3Kept, *ownedApplicationSession, func(context.Context) error, error) {
	// A caller with a deadline of its own, as the start check, gives the
	// helper's start that time: a first start of a large helper outlasts its
	// declared readiness. A caller without one keeps the readiness deadline.
	_, bounded := ctx.Deadline()
	return h.v3.integrationSessionWithin(ctx, account, desktop, name, !bounded)
}

// readHost reads the host entity of the integration's connection context.
func (h *applicationsHost) readHost(ctx context.Context, account, name string) (hostFacts, error) {
	if h.integrationCalls != nil {
		return h.integrationCalls.host(ctx, name)
	}
	_, s, authorize, err := h.connectionSession(ctx, account, name)
	if err != nil {
		return hostFacts{}, err
	}
	instance := s.bindingValue().instance
	request := appmodel.ReadRequest{Context: appmodel.ContextRef{Instance: instance, Context: "connection", Epoch: "e1"}}
	args, err := appmodel.ToJSON(&request)
	if err != nil {
		return hostFacts{}, err
	}
	call := appmodel.GatewayCall{Application: name, Instance: instance, Tool: "app_read", Arguments: appmodel.Raw(args)}
	raw, err := s.call(ctx, &call, func(raw []byte) error { _, err := appmodel.DecodeContextSnapshot(raw); return err },
		func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
			return authorize(ctx)
		})
	if err != nil {
		return hostFacts{}, err
	}
	snapshot, err := appmodel.DecodeContextSnapshot(raw)
	if err != nil {
		return hostFacts{}, err
	}
	for _, e := range snapshot.Entities {
		if e.ID == "host" {
			var f hostFacts
			if err := json.Unmarshal([]byte(e.Properties), &f); err != nil {
				return hostFacts{}, err
			}
			if f.Checked != nil && !*f.Checked {
				return hostFacts{}, errHelperUnchecked
			}
			return f, nil
		}
	}
	return hostFacts{}, errors.New("the connection context has no host entity")
}

// checkInstalledIntegrations runs after a discovery pass. Each registered
// integration installed in an integrations folder is checked once per
// registration in this runtime: an install connects it, and an app whose own
// update rewrote its settings is repaired. The check writes log lines and
// asks no question. The pass's duration is logged.
func (h *applicationsHost) checkInstalledIntegrations(ctx context.Context) {
	d := h.directory
	started := time.Now()
	checked := 0
	// Each app is checked side by side: a helper that does not answer holds
	// no other app's row.
	var all sync.WaitGroup
	for name, program := range d.registeredPrograms(ctx) {
		if _, ok := underIntegrationRoot(program); !ok {
			continue
		}
		revision := d.registeredRevisions(ctx)[name]
		if !h.checkedOnce(name, revision) {
			continue
		}
		all.Add(1)
		go func() {
			defer all.Done()
			h.checkWithin(ctx, name)
		}()
		checked++
	}
	all.Wait()
	if checked > 0 {
		log.Printf("applications: connection check of %d installed integrations took %s", checked, time.Since(started).Round(time.Millisecond))
	}
}

// checkWithin runs name's start check and waits for it while the check's
// budget lasts. A check still running when its budget ends is left to finish
// alone: the pass ends without it, name counts as not checked, and the next
// request starts a fresh pass that checks name again.
func (h *applicationsHost) checkWithin(ctx context.Context, name string) {
	steps := &checkStepName{budget: make(chan context.Context, 1)}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		h.checkApp(context.WithValue(ctx, checkStepKey{}, steps), h.directory.owner, name)
	}()
	var check context.Context
	select {
	case <-ended:
		return
	case check = <-steps.budget:
	}
	select {
	case <-ended:
		return
	case <-check.Done():
	}
	select {
	case <-ended:
		return
	default:
	}
	if ctx.Err() != nil || h.stopping() {
		return
	}
	if h.repairing(name) {
		slog.Info("applications: a connection check's repair outlasts its budget; its end writes the app's row", "app", name, "budget", startCheckBudget)
		return
	}
	slog.Warn("applications: a connection check did not end within its budget; the pass goes on without it and the next request checks the app again",
		"app", name, "step", currentCheckStep(check), "budget", startCheckBudget)
	h.awaitAnswer(name)
}

// checkStepName is the step an app's start check stands in, for the line a
// check that outlasts its budget writes. budget receives the check's own
// context once the check has made it.
type checkStepName struct {
	step   atomic.Pointer[string]
	budget chan context.Context
}

// checkBudget hands the check's own context to the pass that waits for it.
func checkBudget(ctx context.Context) {
	if s, ok := ctx.Value(checkStepKey{}).(*checkStepName); ok && s.budget != nil {
		select {
		case s.budget <- ctx:
		default:
		}
	}
}

type checkStepKey struct{}

// checkStep records that the check of ctx begins step.
func checkStep(ctx context.Context, step string) {
	if s, ok := ctx.Value(checkStepKey{}).(*checkStepName); ok {
		s.step.Store(&step)
	}
}

// currentCheckStep is the step the check of ctx stands in, or "" for a
// check that records none.
func currentCheckStep(ctx context.Context) string {
	if s, ok := ctx.Value(checkStepKey{}).(*checkStepName); ok {
		if step := s.step.Load(); step != nil {
			return *step
		}
	}
	return ""
}

// checkAgainAfter asks for the next check of name after a check without an
// answer, at the next real event: the end of a running installer
// transaction, a change of the helper's file during the check (one pass per
// file seen), a change of the integrations folder, or the Apps page opening.
func (h *applicationsHost) checkAgainAfter(runtimeCtx context.Context, name string, before string) {
	d := h.directory
	h.connectionChecks.Lock()
	if h.connectionUnanswered == nil {
		h.connectionUnanswered = map[string]bool{}
	}
	if _, known := h.connectionUnanswered[name]; !known {
		h.connectionUnanswered[name] = true
	}
	h.connectionChecks.Unlock()
	if decision := integrationRemovalCheck(runtimeCtx); decision.wait != nil {
		slog.Info("applications: the start check met an installer transaction; it checks again when the transaction ends", "app", name)
		d.holdDuringInstallerTransaction(runtimeCtx, name, "", decision.wait)
		return
	}
	after := h.helperFile(runtimeCtx, name)
	if after == "" || before == after {
		return
	}
	h.connectionChecks.Lock()
	seen := h.connectionRetried[name]
	if seen == after {
		h.connectionChecks.Unlock()
		return
	}
	if h.connectionRetried == nil {
		h.connectionRetried = map[string]string{}
	}
	h.connectionRetried[name] = after
	h.connectionChecks.Unlock()
	slog.Info("applications: the helper's file changed during the start check; it is checked again", "app", name)
	if d.integrationRecheck != nil {
		d.integrationRecheck()
	}
}

// checkAgainNow asks for the next discovery pass at once, which checks name
// again; a pass that runs now is followed by one more.
func (h *applicationsHost) checkAgainNow(name string) {
	if h.directory == nil || h.directory.integrationRecheck == nil {
		return
	}
	slog.Info("applications: the repaired settings were not read back within the check's budget; the next check follows at once", "app", name)
	h.directory.integrationRecheck()
}

// pageOpened asks for one new check of the apps whose last check got no
// answer. Each app is asked for once by the page until a real event: an
// installer's end, a change of its helper's file, an announcement of a
// helper or a start of the runtime. Requests while a pass runs fold into one
// more pass.
func (h *applicationsHost) pageOpened(ctx context.Context) {
	h.connectionChecks.Lock()
	names := make([]string, 0, len(h.connectionUnanswered))
	for name := range h.connectionUnanswered {
		names = append(names, name)
	}
	h.connectionChecks.Unlock()
	files := map[string]string{}
	for _, name := range names {
		files[name] = h.helperFile(ctx, name)
	}
	ask := false
	h.connectionChecks.Lock()
	for name, open := range h.connectionUnanswered {
		file, seen := files[name]
		if !seen {
			continue
		}
		asked := h.connectionPageAsked[name]
		if !open && (asked == "" || file == "" || asked == file) {
			continue
		}
		h.connectionUnanswered[name] = false
		if h.connectionPageAsked == nil {
			h.connectionPageAsked = map[string]string{}
		}
		h.connectionPageAsked[name] = file
		ask = true
	}
	h.connectionChecks.Unlock()
	if ask && h.directory.integrationRecheck != nil {
		h.directory.integrationRecheck()
	}
}

// connectionEvent asks for one new check of the apps whose last check got
// no answer.
func (h *applicationsHost) connectionEvent() {
	h.connectionChecks.Lock()
	ask := len(h.connectionUnanswered) > 0 && h.directory != nil && h.directory.integrationRecheck != nil
	for name := range h.connectionUnanswered {
		// The event's own pass spends its ask; without one, the next
		// opening of the Apps page asks.
		h.connectionUnanswered[name] = !ask
	}
	h.connectionChecks.Unlock()
	if ask {
		h.directory.integrationRecheck()
	}
}

// answered records an answer of name's helper: no further check is asked
// for, and the next silence starts from the first pause.
func (h *applicationsHost) answered(name string) {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	delete(h.connectionUnanswered, name)
	delete(h.connectionRecheckPause, name)
}

// connectionRecheckFirst is the first pause before a check without an
// answer is made again; each later pause doubles while the helper stays
// silent, and after connectionRecheckMost no pass is asked for until a real
// event. An answer resets the pause.
var (
	connectionRecheckFirst = 15 * time.Second
	connectionRecheckMost  = 8 * time.Minute
)

// awaitAnswer records a check of name without an answer from its helper.
// The next discovery pass checks name again; the helper's announcement, an
// opening of the Apps page or the end of the next pause asks for that pass.
func (h *applicationsHost) awaitAnswer(name string) {
	h.forgetCheck(name)
	h.connectionChecks.Lock()
	if h.connectionUnanswered == nil {
		h.connectionUnanswered = map[string]bool{}
	}
	if _, known := h.connectionUnanswered[name]; !known {
		h.connectionUnanswered[name] = true
	}
	if h.connectionRecheckPause == nil {
		h.connectionRecheckPause = map[string]time.Duration{}
	}
	pause := h.connectionRecheckPause[name]
	switch {
	case pause == 0:
		pause = connectionRecheckFirst
	case pause <= connectionRecheckMost:
		pause *= 2
	}
	h.connectionRecheckPause[name] = pause
	pending := h.connectionRecheckTimer[name]
	h.connectionChecks.Unlock()
	if pause > connectionRecheckMost || pending || h.directory == nil || h.directory.integrationRecheck == nil {
		return
	}
	recheck := h.directory.integrationRecheck
	h.connectionChecks.Lock()
	if h.connectionRecheckTimer == nil {
		h.connectionRecheckTimer = map[string]bool{}
	}
	h.connectionRecheckTimer[name] = true
	h.connectionChecks.Unlock()
	timer := time.AfterFunc(pause, func() {
		h.connectionChecks.Lock()
		delete(h.connectionRecheckTimer, name)
		_, open := h.connectionUnanswered[name]
		h.connectionChecks.Unlock()
		if open && !h.stopping() {
			recheck()
		}
	})
	if h.ctx != nil {
		context.AfterFunc(h.ctx, func() { timer.Stop() })
	}
}

// helperFile is the identity key (fileid.FileKey) of the file the registered
// program of name names now, or "" when there is none. The key is read now,
// so a later change of what the path names counts as a change of the file.
func (h *applicationsHost) helperFile(ctx context.Context, name string) string {
	program, ok := h.directory.registeredPrograms(ctx)[name]
	if h.helperPath != nil {
		program, ok = h.helperPath(name), true
	}
	if !ok {
		return ""
	}
	key, err := fileid.FileKey(program)
	if err != nil {
		return ""
	}
	return key
}

// errTurnedOffDuringRepair ends a repair whose app was turned off while it
// ran.
var errTurnedOffDuringRepair = errors.New("applications: the app was turned off during the repair")

// repairWithin is the context of name's repair: the helper's declared
// readiness deadline from the runtime's context, or the check's own
// context when the helper declares none.
func (h *applicationsHost) repairWithin(runtimeCtx, check context.Context, name string) (context.Context, context.CancelFunc) {
	var readiness time.Duration
	switch {
	case h.repairReadiness != nil:
		readiness = h.repairReadiness(name)
	case h.v3 != nil:
		if k, err := h.v3.load(check, nil, name); err == nil {
			readiness = time.Duration(k.manifest.Host.ReadinessDeadlineMs) * time.Millisecond
		}
	}
	if readiness <= 0 {
		return check, func() {}
	}
	return context.WithTimeout(runtimeCtx, readiness)
}

// startRepair marks name's repair as running and reports false when one
// already runs.
func (h *applicationsHost) startRepair(name string) bool {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	if h.connectionRepairing[name] {
		return false
	}
	if h.connectionRepairing == nil {
		h.connectionRepairing = map[string]bool{}
	}
	h.connectionRepairing[name] = true
	return true
}

// endRepair marks name's repair as ended.
func (h *applicationsHost) endRepair(name string) {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	delete(h.connectionRepairing, name)
}

// repairing reports whether name's repair runs.
func (h *applicationsHost) repairing(name string) bool {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	return h.connectionRepairing[name]
}

// forgetCheck lets the next discovery pass check name again.
func (h *applicationsHost) forgetCheck(name string) {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	delete(h.connectionChecked, name)
}

// checkedOnce reports true the first time it sees name at revision.
func (h *applicationsHost) checkedOnce(name, revision string) bool {
	h.connectionChecks.Lock()
	defer h.connectionChecks.Unlock()
	if h.connectionChecked == nil {
		h.connectionChecked = map[string]string{}
	}
	if h.connectionChecked[name] == revision {
		return false
	}
	h.connectionChecked[name] = revision
	return true
}

// integrationCalls stands in for an integration's instance in tests that
// do not start its program.
type integrationCalls interface {
	command(ctx context.Context, name, tool string) (appmodel.CommandResult, error)
	host(ctx context.Context, name string) (hostFacts, error)
}

// connectionWords is the Activity line for what connected an app:
// the person's Turn on, or OpenAbstractions for <App> installed on this
// computer. Any other basis has its own line elsewhere.
func connectionWords(by applications.ConnectedBy, title string) string {
	switch by {
	case applications.ConnectedByTurnOn:
		return "You turned on " + title + " on the Apps page."
	case applications.ConnectedByYourInstall, applications.ConnectedByInstall:
		return title + " was connected because OpenAbstractions for " + title + " is on this PC."
	}
	return ""
}

// writeConnectionActivity writes what connected the app named name to
// Activity, under its registered title.
func (h *applicationsHost) writeConnectionActivity(name string, by applications.ConnectedBy) {
	if h.v3 == nil || h.v3.policy == nil {
		return
	}
	title := h.directory.applicationTitle(name)
	if title == "" {
		title = name
	}
	if words := connectionWords(by, title); words != "" {
		h.v3.policy.writeActivity("application.connection.connected", words, map[string]string{"app": name})
	}
}

// stopping reports a runtime whose Close has begun: work it started ends
// without recording the stop as the app's answer.
func (h *applicationsHost) stopping() bool {
	return h.ctx != nil && h.ctx.Err() != nil
}
