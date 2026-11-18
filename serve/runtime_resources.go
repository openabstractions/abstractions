package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	job "github.com/openabstractions/abstraction-job/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// runtimeDownloadWakeEnforcer designates this runtime process, which retains
// authenticated job receipts. Another process running the same image gains no
// designation. The original subject still needs its existing awake rule.
func runtimeDownloadWakeEnforcer(ctx context.Context, peer *identity.Peer, action, resource string) bool {
	if ctx.Err() != nil || action != resourceservice.ActionHold || resource != resourceservice.ResourceAwake {
		return false
	}
	caller, err := identity.SubjectOf(peer, resourceservice.Bound)
	if err != nil {
		return false
	}
	me, err := identity.Self()
	if err != nil {
		return false
	}
	account, err := me.Account()
	if err != nil || caller.Account != account {
		return false
	}
	process, err := peer.Process.AtLeast(resourceservice.Bound.Process)
	return err == nil && !process.Recycled && process.PID == os.Getpid()
}

// The resource table is who holds a scarce resource on this machine. The
// runtime composes it from three sources and adds nothing of its own: the
// platform instrument, which measures a process's hold and attributes it to a
// program and an account; the host adapters' own model lists, which are the
// engines' claims that a model is resident and carry no amount
// (CONTRACT.md RES-T3, research/resources/MEASUREMENT-2026-09-22.md); and the
// lease book, whose live leases are rows of the resource they were granted on.

// claimedHostPrefix names a claimed row's holder when the holder is an HTTP
// engine the router reads. A host declaration carries a base URL and no
// image, so there is no absolute path and no account to give it, and
// CONTRACT.md RES-T1 forbids inventing one.
const claimedHostPrefix = "host:"

// leaseBookFile is the lease book inside the runtime's state directory.
const leaseBookFile = "leases.json"

// legacyLeaseAudits are the lease audit files earlier versions wrote beside
// the book. The book's records are the runtime's log records now (resource
// RES-L10), and the runtime removes these once at start.
var legacyLeaseAudits = []string{"audit.jsonl", "audit.jsonl.1"}

// hostClaims is each host adapter's resident model list as claims of card:0.
// hosts is the router's last survey, read and never provoked: the router's own
// residency read goes the other way, through tableResidency, and a claims
// callback that surveyed would make the two a loop. A host that is down claims
// nothing; its last model list is not evidence that it still holds anything.
func hostClaims(hosts func() []router.HostState) resourceservice.Claims {
	return func() []resourceservice.Claim {
		var out []resourceservice.Claim
		for _, h := range hosts() {
			// A native provider holds a lease of its own for each resident
			// (MODELHOST-H1); a claim beside it would list it twice.
			if !h.Up || h.Wire == router.WireNative {
				continue
			}
			for _, name := range h.Resident {
				out = append(out, resourceservice.Claim{Resource: instrument.Card0,
					Program: claimedHostPrefix + h.Host, Detail: name})
			}
		}
		return out
	}
}

// runtimeResources is the table this runtime serves and the lease book beside
// it. The book is nil when the runtime has no state directory to keep leases
// in: a lease that does not survive a restart is not a lease (RES-L4), and a
// runtime without durable state serves the read-only table alone.
type runtimeResources struct {
	table *resourceservice.Table
	book  *resourceservice.Book
	// log carries the book's records into the runtime's own log.
	log  *slog.Logger
	path string
	// unhookStanding removes the rights change hook that rechecks the
	// book's leases (recheckLeasesOnChange).
	unhookStanding func()
}

func (r *runtimeResources) close() {
	if r != nil {
		r.stopStanding()
	}
}

func (r *runtimeResources) stopStanding() {
	if r != nil && r.unhookStanding != nil {
		r.unhookStanding()
	}
}

// composeResources builds the table this runtime serves over this platform's
// instrument, and the lease book that grants and asks back what the table
// reports. The book's claims go into the table, so one reader sees the grants
// and the holds together. Every ask, yield and refusal is a record in logs,
// the runtime's own log; a nil logs records nothing.
func composeResources(state string, r *router.Router, rights *runtimeRights, logs logstore.Sink, report func(error)) *runtimeResources {
	hosts := func() []router.HostState {
		states, _, _, _, _ := r.CommittedResidency()
		return states
	}
	composed := &runtimeResources{}
	fromBook := func() []resourceservice.Claim {
		if composed.book == nil {
			return nil
		}
		return composed.book.Claims()()
	}
	composed.table = resourceservice.NewTable(instrument.Detect(),
		resourceservice.JoinClaims(hostClaims(hosts), fromBook), 0)
	// A fresh read re-surveys the hosts hostClaims reads from, so a claimed
	// host: row a yield already cleared is gone from a fresh read and not
	// left standing on the router's last survey (CONTRACT.md RES-T3).
	// On 2026-09-22, ten LM Studio Router.Survey calls after one warm-up,
	// with no model loaded, measured 3.1-16.6ms each (commit
	// 15f1dc984736b574a034e4da09c5d4d2d308e41f; see
	// openabstractions-flat/abstraction-resource/HISTORY.md, 2026-09-23 F5).
	// These measurements describe that historical no-model survey.
	composed.table.SetRefresh(r.Survey)
	if state == "" {
		return composed
	}
	composed.path = filepath.Join(state, "resources")
	if logs != nil {
		composed.log = slog.New(&recordHandler{sink: logs, report: func(err error) { report(fmt.Errorf("runtime resources: record: %w", err)) }})
	}
	removeLegacyLeaseAudits(composed.path, report)
	book, err := resourceservice.OpenBook(leaseBookOptions(composed, r, rights, job.Platform))
	if err != nil {
		report(fmt.Errorf("runtime resources: %w", err))
		return composed
	}
	composed.book = book
	composed.unhookStanding = recheckLeasesOnChange(rights, book)
	return composed
}

// leaseBookOptions is the lease book composeResources opens: the table, the
// runtime's log, the book file under the runtime's state, the
// rights decisions, and wake, the platform's system-required request every
// live wake lease keeps (resource CONTRACT.md RES-A1). The display follows
// the person's settings. Tests pass a stand-in.
func leaseBookOptions(composed *runtimeResources, r *router.Router, rights *runtimeRights, wake job.Holder) resourceservice.BookOptions {
	return resourceservice.BookOptions{
		Table:           composed.table,
		Log:             composed.log,
		Path:            filepath.Join(composed.path, leaseBookFile),
		Hold:            holdPolicy(rights),
		Asking:          retiredKeepNotes(rights, filepath.Join(composed.path, retiredKeepFile)),
		KeepSystemAwake: keepAwake(wake),
		Standing:        standingPolicy(rights),
	}
}

// removeLegacyLeaseAudits removes the lease audit files an earlier version
// left in dir. Only regular files go; a link, or a dir that is no plain
// folder, is left alone. One INFO line names the count.
func removeLegacyLeaseAudits(dir string, report func(error)) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	removed := 0
	for _, name := range legacyLeaseAudits {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(path); err != nil {
			report(fmt.Errorf("runtime resources: leftover lease audit: %w", err))
			continue
		}
		removed++
	}
	if removed > 0 {
		runtimeDiagnostic(logstore.LevelInfo, fmt.Sprintf("runtime: removed %d leftover lease audit files; lease records are in the runtime log now", removed))
	}
}

// recordHandler writes each slog record as one record to sink, the runtime's
// own log, at the record's level with its attributes as strings.
type recordHandler struct {
	sink   logstore.Sink
	report func(error)
	attrs  []slog.Attr
	group  string
}

func (h *recordHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	add := func(a slog.Attr) bool {
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		attrs[key] = a.Value.Resolve().String()
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	err := h.sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(r.Time), Level: logstore.Level(r.Level), Msg: r.Message, Attrs: attrs})
	if err != nil && h.report != nil {
		h.report(err)
	}
	return err
}

func (h *recordHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &c
}

func (h *recordHandler) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		name = c.group + "." + name
	}
	c.group = name
	return &c
}

// standingPolicy decides ActionHold again for a live lease's holder by the
// subject the lease names, so the book ends the card and wake leases of a
// program whose grant was revoked, blocked or expired (resource CONTRACT.md
// RES-L7, RES-A1). It asks nobody: the holder's next acquire is what asks
// again.
func standingPolicy(rights *runtimeRights) resourceservice.SubjectPolicy {
	return func(ctx context.Context, who resourceservice.Subject, action, resource string) error {
		if rights == nil {
			return resourceservice.ErrPolicyUnavailable
		}
		// A renewal decides for the caller the lease service proved; its
		// peer binds the decision as the acquire's did.
		ctx = withCallerPeer(ctx, resourceservice.CallerPeer(ctx))
		decision := rights.decide(ctx, rightswire.Subject{Account: who.Account, Program: who.Program}, action, resource)
		return resourceStandingRefusal(decision.Outcome, who, resource)
	}
}

func resourceStandingRefusal(outcome rightswire.DecisionOutcome, who resourceservice.Subject, resource string) error {
	if outcome == rightswire.DecisionOutcomePermitted {
		return nil
	}
	if enforce.Evaluated(outcome) {
		return errors.New("no rule permits " + who.Program + " to hold " + resource)
	}
	return fmt.Errorf("%w: %s", resourceservice.ErrPolicyUnavailable, outcome)
}

// recheckLeasesOnChange has every committed rights change end the leases it
// revoked before the edit replies, so the person's revoke in the Panel or on
// the command line ends a card or wake hold at once (resource RES-L7, RES-A1;
// rights RIGHTS-R23). A rule's expiry reaches the book the same way, from
// the decision policy's timer. The returned function removes the hook.
func recheckLeasesOnChange(rights *runtimeRights, book *resourceservice.Book) func() {
	if rights == nil || rights.policy == nil || book == nil {
		return func() {}
	}
	return recheckRightsOnChange(rights, book.RecheckChecked)
}

// keepAwake adapts a job.Holder to the lease book's KeepSystemAwake: one platform
// request, released by the book when the last acquired wake lease ends.
func keepAwake(holder job.Holder) func(why string) (func(), error) {
	return func(why string) (func(), error) {
		held, err := holder.Hold("openabstractions", why)
		if err != nil {
			return nil, err
		}
		return func() {
			//unchecked: the platform holder's Release reports nothing; the request ends with the call
			held.Release()
		}, nil
	}
}

// holdPolicy decides ActionHold for the asking caller on the resource it asked
// for (CONTRACT.md RES-L1). A runtime with no policy decides nothing, and
// every Acquire reads unavailable: an absent policy is never permission.
func holdPolicy(rights *runtimeRights) resourceservice.Policy {
	return func(ctx context.Context, peer *identity.Peer, action, resource string) error {
		if rights == nil {
			return resourceservice.ErrPolicyUnavailable
		}
		if err := rights.Require(ctx, peer, action, resource); err != nil {
			return holdRefusal(err)
		}
		return nil
	}
}

// retiredKeepFile records the programs whose stored keep rule the runtime
// has already logged as no longer applying.
const retiredKeepFile = "retired-keep-rules.json"

// retiredKeepNotes hears each holder program before its lease is asked to
// yield. A rule of the person's that denies ActionYield on that program is
// read, never applied: the newest request gets the memory. The first time
// the runtime meets one for a program it writes one log line and records
// the program in file.
func retiredKeepNotes(rights *runtimeRights, file string) func(context.Context, string) {
	var mu sync.Mutex
	var noted map[string]bool
	return func(ctx context.Context, program string) {
		if rights == nil || program == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if noted == nil {
			noted = map[string]bool{}
			if raw, err := os.ReadFile(file); err == nil {
				var programs []string
				if json.Unmarshal(raw, &programs) == nil {
					for _, p := range programs {
						noted[p] = true
					}
				}
			}
		}
		if noted[program] {
			return
		}
		if rights.decideOwn(ctx, resourceservice.ActionYield, program).Outcome != rightswire.DecisionOutcomeDenied {
			return
		}
		noted[program] = true
		slog.Info("Keep memory for "+identity.ProgramFileTitle(program)+" no longer applies: the app that needs memory last gets it.", "program", program)
		programs := make([]string, 0, len(noted))
		for p := range noted {
			programs = append(programs, p)
		}
		slices.Sort(programs)
		raw, _ := json.Marshal(programs)
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			slog.Warn("resource: the retired keep rules seen could not be recorded", "error", err)
		}
	}
}

// holdRefusal separates an evaluated refusal from a decision that was never
// obtained. Only the second reads unavailable; Rights owns the evaluated set.
func holdRefusal(err error) error {
	var decision *enforce.DecisionError
	if errors.As(err, &decision) && enforce.Evaluated(decision.DecisionOutcome()) {
		return err
	}
	return fmt.Errorf("%w: %v", resourceservice.ErrPolicyUnavailable, err)
}

// tableResidency is how the router learns who holds the card: the table's
// verified rows for card:0, in the GiB the router reports. A claimed row is
// left out, because the router already carries what each host says it holds
// as that host's resident model list.
type tableResidency struct{ table *resourceservice.Table }

func (t tableResidency) Holders(fresh bool) ([]router.Holder, error) {
	state, err := t.table.Holders(instrument.Card0, fresh)
	if err != nil {
		return nil, err
	}
	var out []router.Holder
	for _, row := range state.Holders {
		if row.Evidence != rwire.EvidenceVerified {
			continue
		}
		out = append(out, router.Holder{Program: row.Program, Account: row.Account, GiB: giB(row.Amount)})
	}
	return out, nil
}

// holds reports whether program holds resource under a verified lease, a
// loaded engine; a table that cannot answer counts as held, so a caller that
// would restart the holder waits.
func (r *runtimeResources) holds(program, resource string) bool {
	state, err := r.table.Holders(resource, false)
	if err != nil {
		return true
	}
	for _, row := range state.Holders {
		if row.Evidence == rwire.EvidenceVerified && oasetup.SamePrograms(row.Program, program) {
			return true
		}
	}
	return false
}

// giB is bytes as the two decimals the router's residency answer reports.
func giB(bytes int64) float64 {
	return float64(int64(float64(bytes)/(1<<30)*100+0.5)) / 100
}

// resourceTableEndpoint follows the runtime's endpoint selection for table@1
// and leases@1, which share one endpoint.
func resourceTableEndpoint(options runtimeFlags) (string, error) {
	return options.companionEndpoint("resource-table-v1", "resource-table", "resource-table")
}

// resourceRules are the exact rules installation writes for each operator
// program: holding the card and the wake. Asking a lease back needs no
// rule: the newest request gets the memory (RES-L3).
func resourceRules() []installationRule {
	return []installationRule{
		{resourceservice.ActionHold, instrument.Card0},
		{resourceservice.ActionHold, resourceservice.ResourceAwake},
	}
}
