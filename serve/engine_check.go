package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	resourceclient "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// engineCheckBudget is the whole check's default bound: the E1 target of
// designs/0.9.0/engine-adoption.md, ten minutes.
const engineCheckBudget = 10 * time.Minute

// engineCheckIdle is the idle time the check's modelhostd unloads the engine
// after. The exit record case waits for that unload when no yield ran.
const engineCheckIdle = 30 * time.Second

// engineCheckWhy is the provenance of the rules check writes.
const engineCheckWhy = "engine check"

// engineCheckModelhost is the modelhostd the runtime starts for the package:
// the one beside this command. Tests name a build of their checkout.
var engineCheckModelhost = func() string { return siblingProgram(modelHostProgram) }

// The case names of the engine profile, in the report's order; each
// contract in serves is a case named by its wire name, after listing.
const (
	caseManifest = "manifest"
	caseInstall  = "install"
	caseListing  = "listing (the runtime's model listing, router@1 Models)"
	caseYield    = "yield"
	caseExit     = "exit record"
	caseSockets  = "sockets"
	caseLoans    = "loans"
)

// engineCheck is one run of the engine profile against the check's own
// isolated runtime.
type engineCheck struct {
	dir        string
	forceYield bool
	// extra are the serve-package arguments the check passes for the
	// package's model: --part ROLE=PATH and --option NAME=VALUE.
	extra       []string
	shared      engineShare
	options     serviceOptions
	diagnostics io.Writer

	w        *waiting
	machine  *client.Machine
	manifest *engine.EngineManifest
	// engineProgram is the installed engine's program, as modelhostd's
	// install record names it inside its state folder.
	engineProgram string

	modelhost string
	// self is this command's own program: the isolated runtime's program,
	// its operator and the caller of each contract.
	self     string
	account  string
	provider string
	resource string
	profiles []string
	lastCall time.Time

	// scratch holds the runtime's state and modelhostd's; release lets go
	// of its lock. runtime is the check's own isolated runtime.
	scratch   string
	release   func()
	runtime   *checkRuntime
	hostState string

	cases      map[string]*engineCase
	order      []string
	enginePIDs map[int]time.Time
}

func newEngineCheck(r engineCheckRequest, diagnostics io.Writer) (*engineCheck, error) {
	abs, err := filepath.Abs(r.dir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{abs, r.share.dir} {
		if info, err := os.Stat(dir); dir != "" && (err != nil || !info.IsDir()) {
			return nil, fmt.Errorf("engine package %q is no folder", dir)
		}
	}
	return &engineCheck{dir: abs, forceYield: r.yield, extra: r.extra, shared: r.share, options: r.options, diagnostics: diagnostics,
		cases: map[string]*engineCase{}, enginePIDs: map[int]time.Time{}}, nil
}

// add lists a case as not reached; a step that reaches it sets its result.
func (c *engineCheck) add(name string, rules ...string) {
	c.cases[name] = &engineCase{Case: name, Rules: rules, Result: engineIncomplete, Reason: "not reached"}
	c.order = append(c.order, name)
}

func (c *engineCheck) set(name, result, format string, a ...any) {
	if k := c.cases[name]; k != nil {
		k.Result, k.Reason = result, fmt.Sprintf(format, a...)
	}
}

func (c *engineCheck) passed(name string) bool {
	k := c.cases[name]
	return k != nil && k.Result == enginePass
}

// leaveIncomplete gives every case still not reached the reason the run
// stopped short of it.
func (c *engineCheck) leaveIncomplete(why string) {
	for _, name := range c.order {
		if k := c.cases[name]; k.Result == engineIncomplete && k.Reason == "not reached" {
			k.Reason = "not reached: " + why
		}
	}
}

func (c *engineCheck) report() engineCheckOutput {
	out := engineCheckOutput{Package: c.dir, Provider: c.provider, Cases: []engineCase{}}
	if c.manifest != nil {
		out.Engine = c.manifest.Name
	}
	for _, name := range c.order {
		out.Cases = append(out.Cases, *c.cases[name])
	}
	return out
}

// run runs every case it can reach and returns the report, with the error a
// runtime that did not start exits with.
func (c *engineCheck) run(command string) (engineCheckOutput, error) {
	c.w = newWaiting(c.options.budget)
	defer c.w.stop()
	c.add(caseManifest, "KIT-PK1")
	c.add(caseInstall, "KIT-PK4", "MODELHOST-P1")
	c.add(caseListing, "KIT-PK1", "MODELHOST-P2")
	if !c.readManifest() {
		c.add("contracts", "MODELHOST-P2")
		c.addTail()
		c.leaveIncomplete("the manifest did not pass")
		return c.report(), nil
	}
	for _, contract := range c.manifest.Serves {
		rules := []string{"MODELHOST-P2"}
		if contract == inference.SpeechContract {
			rules = append(rules, "MODELHOST-P3")
		}
		c.add(contract, rules...)
	}
	c.addTail()
	c.loans()
	if !c.prepare() {
		c.leaveIncomplete("the package was not declared")
		return c.report(), nil
	}
	defer c.cleanup()
	if err := c.startRuntime(); err != nil {
		c.leaveIncomplete("the check's own runtime did not start")
		return c.report(), &exitError{exitNotResolved, fmt.Errorf("%s: %w", command, err)}
	}
	if !c.grant() || !c.declare() {
		c.leaveIncomplete("the package was not declared")
		return c.report(), nil
	}
	c.listing()
	// preload@1 evaluates the prefix a conversation opens with, so it runs
	// on the engine before any other call used it.
	calls := slices.Clone(c.manifest.Serves)
	slices.SortStableFunc(calls, func(a, b string) int {
		return boolOrder(b == inference.PreloadContract) - boolOrder(a == inference.PreloadContract)
	})
	for _, contract := range calls {
		c.callContract(contract)
	}
	c.install()
	c.sockets()
	c.share()
	c.yield()
	c.exitRecord()
	c.leaveIncomplete("an earlier case did not pass")
	return c.report(), nil
}

func (c *engineCheck) addTail() {
	c.add(caseYield, "RES-L9", "MODELHOST-P2")
	c.add(caseExit, "MODELHOST-E1")
	c.add(caseSockets, "INF-EL2", "KIT-PK4")
	c.add(caseLoans, "KIT-MB7")
	if c.shared.dir != "" {
		c.add(caseShare, "RES-L9", "RES-T1")
	}
}

// readManifest is the manifest case: the generated reader decodes
// oa-engine.json and its binding is oa-ipc (KIT-PK1).
func (c *engineCheck) readManifest() bool {
	m, err := modelhost.ReadEnginePackage(c.dir)
	if err != nil {
		c.set(caseManifest, engineFail, "%v", err)
		return false
	}
	c.manifest = m
	if m.Binding.Kind != engine.EngineBindingKindOAIPC {
		c.set(caseManifest, engineFail, "binding %s; the engine profile checks oa-ipc packages", m.Binding.Kind)
		return false
	}
	c.provider = engineCheckProvider(m.Name)
	c.profiles = packageProfiles(m.Serves)
	c.set(caseManifest, enginePass, "%s %s by %s decodes with the generated reader; binding oa-ipc; serves %s",
		m.Name, m.Version, m.Publisher, strings.Join(m.Serves, ", "))
	return true
}

// packageProfiles are the router profiles a package's served contracts
// give: chat@3 is chat, speech@1 speech and image@1 image.
func packageProfiles(serves []string) []string {
	var profiles []string
	for _, contract := range serves {
		switch contract {
		case inference.ChatV3Contract:
			profiles = append(profiles, router.ProfileChat)
		case inference.SpeechContract:
			profiles = append(profiles, router.ProfileSpeech)
		case imageContract:
			profiles = append(profiles, router.ProfileImage)
		case inference.EmbedContract:
			profiles = append(profiles, router.ProfileEmbed)
		case inference.VideoContract:
			profiles = append(profiles, router.ProfileVideo)
		}
	}
	return profiles
}

// imageContract is the image wire name a runtime calls a native image
// provider on.
const imageContract = "abstraction.inference/image@1"

// engineCheckProvider is the declaration name check gives a package: a
// provider name (providerName: a-z, 0-9, _ and -, at most 64), each other
// character of the package's name as -.
func engineCheckProvider(name string) string {
	var b strings.Builder
	b.WriteString("engine-check-")
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()[:min(b.Len(), 64)]
}

// loans is KIT-MB7's case: the receiver cases of each part that declares a
// loan kind. Modelhost lends no part to an oa-ipc package before stage E2.
func (c *engineCheck) loans() {
	var lent []string
	for _, part := range c.manifest.Parts {
		if slices.ContainsFunc(part.Loans, func(k engine.LoanKind) bool { return k != engine.LoanKindPath }) {
			lent = append(lent, part.Role)
		}
	}
	if len(lent) == 0 {
		c.set(caseLoans, enginePass, "no part declares loans")
		return
	}
	c.set(caseLoans, engineIncomplete, "parts %s declare loans; modelhost lends parts to an oa-ipc package from stage E2, and their receiver cases run then",
		strings.Join(lent, ", "))
}

// prepare opens this platform's build of the package and names this
// command's own program and account and the modelhostd beside it, before
// any runtime starts.
func (c *engineCheck) prepare() bool {
	if self, err := os.Executable(); err == nil {
		c.self = identity.CanonicalProgramPath(filepath.Clean(self))
	}
	if account, err := user.Current(); err == nil {
		c.account = account.Uid
	}
	c.modelhost = engineCheckModelhost()
	switch {
	case c.modelhost == "":
		c.set(caseInstall, engineIncomplete, "no %s beside this command", modelHostProgram)
		return false
	case c.account == "" || c.self == "":
		c.set(caseInstall, engineIncomplete, "this command's own program or account could not be read")
		return false
	}
	c.modelhost = identity.CanonicalProgramPath(filepath.Clean(c.modelhost))
	if err := c.openPackage(); err != nil {
		if c.w.ctx.Err() != nil {
			c.set(caseInstall, engineIncomplete, "the check's time ended while %s opened the package", modelHostProgram)
			return false
		}
		c.set(caseInstall, engineFail, "%v", err)
		return false
	}
	c.resource = enginePackageResource(c.manifest)
	return true
}

// openPackage has modelhostd open this platform's build of the package, as
// serve-package would, before any runtime starts. A modelhostd without the
// check-package command leaves the check to the install case.
func (c *engineCheck) openPackage() error {
	cmd := childproc.Hidden(exec.CommandContext(c.w.ctx, c.modelhost, "check-package", "--package", c.dir))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	why := strings.TrimSpace(stderr.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == 2 && strings.Contains(why, `unknown command "check-package"`):
		//unchecked: a diagnostic line; the install case still checks the package
		fmt.Fprintf(c.diagnostics, "engine check: %s has no check-package command; the install case opens the package\n", c.modelhost)
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == 1 && why != "":
		return errors.New(strings.TrimPrefix(why, "modelhostd check-package: "))
	case why != "":
		return fmt.Errorf("%s check-package: %s", c.modelhost, why)
	}
	return fmt.Errorf("%s check-package: %w", c.modelhost, err)
}

// startRuntime makes the scratch folder and starts the check's own isolated
// runtime in it, and binds to that runtime as its program.
func (c *engineCheck) startRuntime() error {
	ctx, done := context.WithTimeout(c.w.ctx, engineCheckRuntimeWait)
	defer done()
	report := func(err error) {
		//unchecked: a diagnostic line; the check goes on
		fmt.Fprintf(c.diagnostics, "engine check: %v\n", err)
	}
	var err error
	if c.scratch, c.release, err = newEngineCheckScratch(ctx, report); err != nil {
		return fmt.Errorf("the scratch folder: %w", err)
	}
	c.hostState = filepath.Join(c.scratch, "modelhost")
	if err := os.Mkdir(c.hostState, 0o700); err != nil {
		return fmt.Errorf("modelhostd's state folder: %w", err)
	}
	if c.runtime, err = startEngineCheckRuntime(ctx, c.self, c.scratch); err != nil {
		if runtime.GOOS == "darwin" {
			return fmt.Errorf("This version of OpenAbstractions can't check engine packages on a Mac.\n%w", err)
		}
		return err
	}
	who, _, err := principal()
	if err != nil {
		return err
	}
	c.machine = client.NewVerified(c.runtime.endpoint, listen.ServerExpectation{Principal: who, Program: c.self})
	return nil
}

// grant writes, as the operator of the check's own runtime and with no
// expiry, the rules a person's answers to the first-use questions would
// write for the caller of each contract (architect ruling 48.1): inference
// complete on the provider, the write and read of output:speech for a speech
// engine (INF-S7), and history.read on modelhostd's own records, which the
// install and exit record cases read. The yield writes the hold it asks
// with. modelhostd's hold on its resource is the runtime's own rule for a
// declared provider (FAC-R3). The person's runtime is never touched.
func (c *engineCheck) grant() bool {
	rules := [][2]string{{inference.ActionComplete, inference.ResourceHost(c.provider)}}
	if slices.Contains(c.manifest.Serves, inference.SpeechContract) {
		rules = append(rules, [2]string{contentWriteAction, "output:" + router.ProfileSpeech}, [2]string{contentReadAction, "output:" + router.ProfileSpeech})
	}
	if slices.Contains(c.manifest.Serves, imageContract) {
		rules = append(rules, [2]string{contentWriteAction, "output:" + router.ProfileImage}, [2]string{contentReadAction, "output:" + router.ProfileImage})
	}
	for _, rule := range rules {
		if err := c.permit(c.self, rule[0], rule[1]); err != nil {
			c.set(caseInstall, engineIncomplete, "the rule for this command on the check's runtime: %v", err)
			return false
		}
	}
	if err := c.permitLogRead(c.modelhost); err != nil {
		c.set(caseInstall, engineIncomplete, "the rule for this command to read %s's records on the check's runtime: %v", c.modelhost, err)
		return false
	}
	return true
}

// declare writes the package's provider declaration on the check's runtime,
// the install case's first half.
func (c *engineCheck) declare() bool {
	d := fwire.Declaration{Name: c.provider, Program: c.modelhost, Endpoint: c.provider,
		Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", c.dir,
			"--runtime-program", c.self, "--state", c.hostState, "--idle", engineCheckIdle.String()},
		Transport: fwire.DeclarationTransportNative, Contracts: slices.Clone(c.manifest.Serves),
		Guarantees: []string{inference.GuaranteeLocalOnly}, Models: []string{c.manifest.Name}, Activation: fwire.ActivationOnDemand}
	d.Arguments = append(d.Arguments, c.extra...)
	for _, profile := range c.profiles {
		d.Resources = append(d.Resources, "profile:"+profile)
	}
	if card, ok := strings.CutPrefix(c.resource, "card:"); ok {
		d.Resources = append(d.Resources, ResourceCard(card))
	}
	ctx, done := c.w.call()
	defer done()
	registry, err := c.machine.ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		c.set(caseInstall, engineIncomplete, "the check's runtime's registry: %v", err)
		return false
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err == nil && list.Outcome != fwire.DeclarationListOutcomePage {
		err = errors.New(list.Outcome.String())
	}
	if err != nil {
		c.set(caseInstall, engineIncomplete, "the check's runtime's declarations: %v", err)
		return false
	}
	change, err := registry.WithContext(ctx).Declare(list.Revision, d)
	if err != nil {
		c.set(caseInstall, engineIncomplete, "declaring %s: %v", c.provider, err)
		return false
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		c.set(caseInstall, engineFail, "the check's runtime refused the declaration of %s: %s %s", c.provider, change.Outcome, change.Reason)
		return false
	}
	return true
}

// permit writes program's rule on action and resource in the check's own
// runtime, with no expiry: the runtime and its state end with the check.
func (c *engineCheck) permit(program, action, resource string) error {
	ctx, done := c.w.call()
	defer done()
	operator, err := c.machine.ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	return writeEngineCheckRule(ctx, operator, rights.Subject{Account: c.account, Program: program}, action, resource)
}

// engineCheckRuleOperator reads and writes one exact rule.
type engineCheckRuleOperator interface {
	ReadRuleContext(ctx context.Context, subject rights.Subject, action, resource string) (rightswire.RuleRead, error)
	SetRuleForContext(ctx context.Context, expected string, rule rights.PolicyRule, ttl time.Duration, why string) (rightswire.PolicyEdit, error)
}

// writeEngineCheckRule writes subject's permit on action and resource with
// no expiry. A permit in force counts as written; a Block stops it.
func writeEngineCheckRule(ctx context.Context, operator engineCheckRuleOperator, subject rights.Subject, action, resource string) error {
	for attempt := 0; ; attempt++ {
		read, err := operator.ReadRuleContext(ctx, subject, action, resource)
		if err != nil {
			return err
		}
		if read.Outcome == rightswire.RuleReadOutcomeFound && read.Record != nil && !engineCheckRuleExpired(read.Record.Expires) {
			if !read.Record.Rule.Permit {
				return fmt.Errorf("%s on %s: %w", action, resource, errEngineCheckBlock)
			}
			return nil
		}
		edit, err := operator.SetRuleForContext(ctx, read.Revision, rights.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}, 0, engineCheckWhy)
		if err != nil {
			return err
		}
		if edit.Outcome == rightswire.PolicyEditOutcomeApplied {
			return nil
		}
		if edit.Outcome != rightswire.PolicyEditOutcomeConflict || attempt+1 >= engineCheckEditAttempts {
			return fmt.Errorf("%s on %s: the rights service answered %s", action, resource, edit.Outcome)
		}
	}
}

// engineCheckEditAttempts bounds the reads and edits of one rule whose
// revision moved under it. Each attempt reads the rule again, so a Block that
// arrived meanwhile stops the check. The check's runtime writes its own records between a read
// and an edit, such as the image pin of an unsigned program on its first
// proven call.
const engineCheckEditAttempts = 3

// engineCheckRuleExpired reports whether a rule's expiry has passed. A rule
// with no expiry, or one the check cannot read, stays in force.
func engineCheckRuleExpired(expires string) bool {
	if expires == "" {
		return false
	}
	at, err := time.Parse(rightspolicy.StampFormat, expires)
	return err == nil && !time.Now().Before(at)
}

// errEngineCheckBlock stops a check whose rule meets a person's Block. The
// check never replaces a Block.
var errEngineCheckBlock = errors.New("a Block on the check's runtime refuses it")

// permitLogRead writes this command's abstraction.logging/history.read on
// program's own records, that one application-log@1 target, in the check's
// own runtime: the selector rule the Panel writes for a person who allows
// it.
func (c *engineCheck) permitLogRead(program string) error {
	ctx, done := c.w.call()
	defer done()
	operator, err := c.machine.ResolveRightsOperatorV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	return writeEngineCheckLogRead(ctx, operator, rights.Subject{Account: c.account, Program: c.self}, logReadSelection(program))
}

// engineCheckSelectorOperator reads and writes one selector rule.
type engineCheckSelectorOperator interface {
	ReadSelectorRuleContext(ctx context.Context, subject rights.Subject, selection rightswire.PermissionSelection) (rightswire.SelectorRuleRead, error)
	SetSelectorRuleContext(ctx context.Context, expected string, rule rightswire.SelectorRule, ttl time.Duration, why string) (rightswire.SelectorEdit, error)
}

// writeEngineCheckLogRead writes subject's permit on selection with no
// expiry. A permit in force counts as written; a Block stops it.
func writeEngineCheckLogRead(ctx context.Context, operator engineCheckSelectorOperator, subject rights.Subject, selection rightswire.PermissionSelection) error {
	for attempt := 0; ; attempt++ {
		read, err := operator.ReadSelectorRuleContext(ctx, subject, selection)
		if err != nil {
			return err
		}
		if read.Outcome == rightswire.RuleReadOutcomeFound && read.Record != nil && !engineCheckRuleExpired(read.Record.Expires) {
			if !read.Record.Rule.Permit {
				return errEngineCheckBlock
			}
			return nil
		}
		edit, err := operator.SetSelectorRuleContext(ctx, read.Revision, rightswire.SelectorRule{Subject: subject, Selection: selection, Permit: true}, 0, engineCheckWhy)
		if err != nil {
			return err
		}
		if edit.Outcome == rightswire.PolicyEditOutcomeApplied {
			return nil
		}
		if edit.Outcome != rightswire.PolicyEditOutcomeConflict || attempt >= engineCheckEditAttempts {
			return fmt.Errorf("the rights service answered %s", edit.Outcome)
		}
	}
}

// logReadSelection selects one program's application log records.
func logReadSelection(program string) rightswire.PermissionSelection {
	target := logwire.EncodeApplicationLogResource(&logwire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(program)})
	return rightswire.PermissionSelection{
		Permission: rightswire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector:   rightswire.ResourceSelector{Kind: rightswire.ResourceSelectorKindOne, Target: target}}
}

// cleanup stops the check's own runtime, which stops modelhostd and the
// engine, and removes the scratch folder with every rule, declaration and
// record the check made. It runs on every exit once the package was
// prepared, an interrupt included.
func (c *engineCheck) cleanup() {
	if c.scratch == "" {
		return
	}
	var problems []error
	if c.runtime != nil {
		problems = append(problems, c.runtime.stop())
	}
	problems = append(problems, removeEngineCheckScratch(c.scratch, 30*time.Second))
	c.release()
	if err := errors.Join(problems...); err != nil {
		//unchecked: a diagnostic line; the report already printed
		fmt.Fprintf(c.diagnostics, "engine check: cleanup: %v (the next engine check removes %s)\n", err, c.scratch)
	}
}

// listing reads the runtime's model listing, router@1 Models, for the
// package's model on this provider under each profile its contracts give.
func (c *engineCheck) listing() {
	ctx, done := c.w.call()
	defer done()
	routes, err := c.machine.ResolveRouter(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(caseListing, engineIncomplete, "the runtime's router: %v", err)
		return
	}
	var listed []string
	var last error
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Second) {
		listed, last = nil, nil
		snapshot, err := routes.ModelsContext(ctx, true)
		if err != nil {
			last = err
		}
		hostProfiles := map[string][]string{}
		if hosts, err := routes.HostsContext(ctx, false); err == nil {
			for _, h := range hosts.Hosts {
				hostProfiles[h.Host] = h.Profiles
			}
		}
		for _, family := range snapshot.Models {
			for _, alias := range family.Names {
				if alias.Host != c.provider || alias.Name != c.manifest.Name {
					continue
				}
				profiles := alias.Profiles
				if len(profiles) == 0 {
					profiles = hostProfiles[alias.Host]
				}
				listed = append(listed, profiles...)
			}
		}
		if last == nil && missingProfiles(c.profiles, listed) == nil || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
	}
	switch missing := missingProfiles(c.profiles, listed); {
	case last != nil:
		c.set(caseListing, engineIncomplete, "router@1 Models: %v", last)
	case len(c.profiles) == 0:
		c.set(caseListing, engineIncomplete, "serves names no contract engine check maps to a profile")
	case missing != nil:
		c.set(caseListing, engineFail, "%s on %s is not listed for %s (listed for %v)", c.manifest.Name, c.provider, strings.Join(missing, ", "), listed)
	default:
		c.set(caseListing, enginePass, "%s on %s is listed for %s", c.manifest.Name, c.provider, strings.Join(c.profiles, ", "))
	}
}

func missingProfiles(want, listed []string) []string {
	var missing []string
	for _, p := range want {
		if !slices.Contains(listed, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

// callContract calls one contract through the runtime's inference service
// over OA IPC, the mediation the HTTP gateway's own calls take.
func (c *engineCheck) callContract(contract string) {
	// The first call starts modelhostd, which installs the build, and then
	// the engine.
	ctx, cancel := context.WithTimeout(c.w.ctx, 3*time.Minute)
	defer cancel()
	switch contract {
	case inference.ChatV3Contract:
		text, served, err := c.chat(ctx, "Say hello.")
		switch {
		case err != nil:
			c.set(contract, engineFail, "%v", err)
		case served != c.provider:
			c.set(contract, engineFail, "the reply %q was served by %q, not %s", text, served, c.provider)
		default:
			c.set(contract, enginePass, "the runtime's chat@3 answered %q, served by %s", text, served)
		}
	case inference.SpeechContract:
		speech, err := c.machine.ResolveInferenceSpeech(ctx, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			c.set(contract, engineIncomplete, "the runtime's speech@1: %v", err)
			return
		}
		audio, reply, err := speech.Synthesize(ctx, iwire.SpeechRequest{Model: c.manifest.Name, Voice: "af_sky",
			Text: "Hello from engine check.", Format: iwire.SpeechFormatWav, Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
		c.lastCall = time.Now()
		switch {
		case err != nil:
			c.set(contract, engineFail, "%v", err)
		case reply.Outcome != iwire.ReplyOutcomeCompleted:
			c.set(contract, engineFail, "speech ended %s: %s", reply.Outcome, reply.Reason)
		case len(audio) == 0:
			c.set(contract, engineFail, "speech completed with no audio")
		default:
			// The runtime completes a native speech call only after it read
			// the delivery's bytes through the provider's content-reader@1
			// and they matched the relayed audio (INF-S7); it answers
			// native:content or native:delivery otherwise.
			c.set(contract, enginePass, "the runtime's speech@1 answered %d bytes of %s (%s), which it read through modelhost's content-reader@1",
				len(audio), reply.Delivery.MediaType, reply.Delivery.Digest)
		}
	case imageContract:
		image, err := c.machine.ResolveInferenceImage(ctx, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			c.set(contract, engineIncomplete, "the runtime's image@1: %v", err)
			return
		}
		results, reply, err := image.Generate(ctx, iwire.ImageRequest{Model: c.manifest.Name, Mode: iwire.ImageModeGenerate,
			Prompt: "A red apple on a white table.", Size: "256x256", Count: 1,
			Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
		c.lastCall = time.Now()
		switch {
		case err != nil:
			c.set(contract, engineFail, "%v", err)
		case reply.Outcome != iwire.ReplyOutcomeCompleted:
			c.set(contract, engineFail, "image ended %s: %s", reply.Outcome, reply.Reason)
		case len(results) != 1:
			c.set(contract, engineFail, "image completed with %d results", len(results))
		default:
			// The runtime completes a native image only after it read each
			// delivery through modelhost's content-reader@1, where the
			// relay copied it from the engine's.
			d := results[0].Delivery
			c.set(contract, enginePass, "the runtime's image@1 answered %d bytes of %s (%s), copied from the engine's content-reader@1",
				d.Size, d.MediaType, d.Digest)
		}
	case inference.EmbedContract:
		c.embedCall(ctx)
	case inference.PreloadContract:
		c.preloadCall(ctx)
	case inference.VideoContract:
		c.videoCall()
	default:
		c.set(contract, engineIncomplete, "engine check calls chat@3, embed@1, preload@1, speech@1, image@1 and video@1; %s has no call in the profile yet", contract)
	}
}

// chat runs one chat@3 request to the package's model through the runtime
// and returns the reply's text and the provider that served it.
func (c *engineCheck) chat(ctx context.Context, prompt string) (string, string, error) {
	defer func() { c.lastCall = time.Now() }()
	chat, err := c.machine.ResolveInferenceChatV3(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", "", fmt.Errorf("the runtime's chat@3: %w", err)
	}
	window, err := chat.GetHistoryWindow(ctx)
	if err != nil {
		return "", "", fmt.Errorf("chat@3 GetHistoryWindow: %w", err)
	}
	if window.Outcome != iwire.ChatHistoryOutcomeAvailable || window.Window == nil {
		return "", "", fmt.Errorf("chat@3 GetHistoryWindow: %s", window.Outcome)
	}
	var key [12]byte
	//unchecked: crypto/rand.Read never fails on supported platforms
	_, _ = rand.Read(key[:])
	admission, err := chat.Start(ctx, iwire.RequestV3{
		Identity: jobwire.RequestIdentity{Key: "engine-check-" + hex.EncodeToString(key[:]), HistoryEpoch: window.Window.HistoryEpoch},
		Target:   iwire.ChatTarget{Model: c.manifest.Name},
		Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser,
			Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: prompt}}}},
			Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeLocalOnly}},
	})
	if err != nil {
		return "", "", fmt.Errorf("chat@3 Start: %w", err)
	}
	if admission.Outcome != iwire.ChatStartOutcomeAccepted {
		return "", "", fmt.Errorf("chat@3 Start: %s %s", admission.Outcome, admission.Reason)
	}
	var text strings.Builder
	for cursor := int64(0); ; {
		page, err := chat.Observe(ctx, admission.Request, cursor, 64, 65536, 5000)
		if err != nil {
			return "", "", fmt.Errorf("chat@3 Observe: %w", err)
		}
		if page.Outcome != iwire.PageOutcomePage {
			return "", "", fmt.Errorf("chat@3 Observe: %s", page.Outcome)
		}
		for _, ev := range page.Events {
			if ev.Kind == iwire.ChatEventKindPart && ev.Part != nil {
				text.WriteString(ev.Part.Text)
			}
			if ev.Kind == iwire.ChatEventKindEnd && ev.End != nil {
				served := ""
				if ev.End.ServedBy != nil {
					served = ev.End.ServedBy.Server
				}
				if ev.End.Outcome != iwire.ChatResultOutcomeCompleted {
					return text.String(), served, fmt.Errorf("chat@3 ended %s: %s", ev.End.Outcome, ev.End.Cause)
				}
				return text.String(), served, nil
			}
		}
		cursor = page.Next
	}
}

// install is the install case's second half, read once a call started the
// provider: the declaration is ready with every served contract described
// ready, and modelhostd recorded the installed build (MODELHOST-P1).
func (c *engineCheck) install() {
	if k := c.cases[caseInstall]; k.Result != engineIncomplete || k.Reason != "not reached" {
		return
	}
	ctx, done := context.WithTimeout(c.w.ctx, time.Minute)
	defer done()
	registry, err := c.machine.ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		c.set(caseInstall, engineIncomplete, "the runtime's registry: %v", err)
		return
	}
	// registry@1 Observe answers when the declarations or their readings
	// change, so readiness is read the moment the runtime records it.
	var state *fwire.DeclarationState
	cursor := ""
	for deadline := time.Now().Add(30 * time.Second); ; {
		wait := max(min(time.Until(deadline), watch.MaxWait), 0)
		observed, err := registry.WithContext(ctx).Observe(cursor, wait.Milliseconds())
		if err == nil && observed.Outcome != fwire.DeclarationListOutcomePage {
			err = fmt.Errorf("registry@1 Observe reads %s", observed.Outcome)
		}
		if err != nil {
			c.set(caseInstall, engineIncomplete, "the runtime's declarations: %v", err)
			return
		}
		cursor, state = observed.Cursor, nil
		for i := range observed.Declarations {
			if observed.Declarations[i].Declaration.Name == c.provider {
				state = &observed.Declarations[i]
			}
		}
		if state != nil && state.Readiness == fwire.DeclarationReadinessReady || !time.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
	}
	if state == nil {
		c.set(caseInstall, engineFail, "the runtime lists no declaration %s", c.provider)
		return
	}
	if state.Readiness != fwire.DeclarationReadinessReady {
		c.set(caseInstall, engineFail, "%s reads %s: %s", c.provider, state.Readiness, state.Why)
		return
	}
	var described []string
	for _, contract := range c.manifest.Serves {
		i := slices.IndexFunc(state.Described, func(s fwire.ServiceState) bool { return s.Contract == contract })
		if i < 0 || state.Described[i].Readiness != fwire.ServiceReadinessReady {
			c.set(caseInstall, engineFail, "%s does not describe %s ready", c.provider, contract)
			return
		}
		described = append(described, contract+"=ready")
	}
	records, err := c.modelhostRecords(ctx)
	if err != nil {
		c.set(caseInstall, engineIncomplete, "%s is ready; modelhostd's records were not read: %v", c.provider, err)
		return
	}
	for _, r := range records {
		msg, attrs := recordFields(r)
		if msg == "engine package installed" && attrs["engine"] == c.manifest.Name && engineInsideFolder(c.hostState, attrs["folder"]) {
			if program := filepath.Join(attrs["folder"], filepath.FromSlash(attrs["program"])); attrs["program"] != "" && engineInsideFolder(attrs["folder"], program) {
				c.engineProgram = program
			}
			c.set(caseInstall, enginePass, "the runtime started modelhostd serve-package, which installed and proved %s %s in its engine folder (record at %s); %s describes %s",
				c.manifest.Name, attrs["build"], r.Time, c.provider, strings.Join(described, ", "))
			return
		}
	}
	lastLine := "none"
	if len(records) > 0 {
		msg, _ := recordFields(records[len(records)-1])
		lastLine = strconv.Quote(msg)
	}
	c.set(caseInstall, engineFail, "%s is ready, and modelhostd recorded no installed build of %s in %s (%s; its last line: %s)", c.provider, c.manifest.Name, c.hostState, recordsSeen(records), lastLine)
}

// modelhostRecords reads modelhostd's own records through the runtime's
// application log reader, with this command's rights.
func (c *engineCheck) modelhostRecords(ctx context.Context) ([]logwire.Record, error) {
	reader, err := c.machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	bound := reader.WithContext(ctx)
	return readApplicationRecords(bound, bound, c.modelhostTarget())
}

func (c *engineCheck) modelhostTarget() logwire.ApplicationLogTarget {
	return logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(c.modelhost)}
}

// modelhostRecordAfter reads modelhostd's memory ring after cursor, waiting
// up to wait for a record when none is there; cursor "end" fixes the
// current end without waiting. It returns the cursor after what it read,
// or "" when the runtime keeps no memory ring.
func (c *engineCheck) modelhostRecordAfter(ctx context.Context, cursor string, wait time.Duration) (string, error) {
	reader, err := c.machine.ResolveLoggingReaderV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", err
	}
	page, err := reader.WithContext(ctx).ReadMemory(c.modelhostTarget(), cursor, 64, 65536, false, wait.Milliseconds())
	if err != nil {
		if unknownMethod(err) {
			return "", nil
		}
		return "", err
	}
	switch page.Outcome {
	case logwire.HistoryPageOutcomePage:
		return page.Next, nil
	case logwire.HistoryPageOutcomeUnsupported:
		return "", nil
	}
	return "", historyOutcomeError(page.Outcome)
}

// enginePrograms names the installed engine's running processes.
func (c *engineCheck) engineProcesses() (map[int]time.Time, error) {
	if c.engineProgram == "" {
		return nil, errors.New("modelhostd's install record names no engine program")
	}
	return engineTree(c.engineProgram)
}

// engineInsideFolder reports whether path lies inside folder, by file
// identity (identity.Within); a folder that cannot be read answers false.
func engineInsideFolder(folder, path string) bool {
	if folder == "" || path == "" {
		return false
	}
	inside, err := identity.Within(path, folder)
	return err == nil && inside
}

// sockets is the socket check (INF-EL2): the engine's process tree, each
// process running the installed program and those it started, holds no TCP
// socket in any state and no bound UDP socket.
func (c *engineCheck) sockets() {
	if !c.anyContractPassed() {
		return
	}
	tree, err := c.engineProcesses()
	if err != nil {
		c.set(caseSockets, engineIncomplete, "%v", err)
		return
	}
	if len(tree) == 0 {
		c.set(caseSockets, engineIncomplete, "no process runs %s", c.engineProgram)
		return
	}
	for pid, started := range tree {
		c.enginePIDs[pid] = started
	}
	if err := enginelaunch.CheckSocketOnly(nil, treeContains(tree)); err != nil {
		c.set(caseSockets, engineFail, "%v", err)
		return
	}
	c.set(caseSockets, enginePass, "the engine's tree, %s, holds no TCP or UDP socket", pidList(tree))
}

func (c *engineCheck) anyContractPassed() bool {
	return slices.ContainsFunc(c.manifest.Serves, c.passed)
}

func treeContains(tree map[int]time.Time) identity.TreeContains {
	return func(pid int, started time.Time) (bool, error) {
		at, in := tree[pid]
		return in && at.Equal(started), nil
	}
}

func pidList(tree map[int]time.Time) string {
	var pids []int
	for pid := range tree {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	words := make([]string, len(pids))
	for i, pid := range pids {
		words[i] = "pid " + strconv.Itoa(pid)
	}
	return strings.Join(words, ", ")
}

// engineLease is modelhostd's lease on the engine's resource in the table,
// or "".
func (c *engineCheck) engineLease(ctx context.Context) (string, error) {
	table, err := c.machine.ResolveResourceTable(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", err
	}
	state, err := table.HoldersContext(ctx, c.resource, true)
	if err != nil {
		return "", err
	}
	lease := ""
	for _, row := range state.Holders {
		if row.Lease != "" && identity.SameSubjectProgram(row.Program, c.modelhost) && (lease == "" || strings.Contains(row.Detail, c.manifest.Name)) {
			lease = row.Lease
		}
	}
	return lease, nil
}

// yield is the RES-L9 case: the loaded engine holds a lease on its
// resource; asked for that resource, it stops and the lease is released;
// the next call loads it again.
func (c *engineCheck) yield() {
	if !c.passed(inference.ChatV3Contract) {
		return
	}
	ctx, cancel := context.WithTimeout(c.w.ctx, 4*time.Minute)
	defer cancel()
	if _, _, err := c.chat(ctx, "Are you loaded?"); err != nil {
		c.set(caseYield, engineFail, "loading the engine: %v", err)
		return
	}
	before, err := c.engineLease(ctx)
	if err != nil {
		c.set(caseYield, engineIncomplete, "the resource table: %v", err)
		return
	}
	if before == "" {
		c.set(caseYield, engineFail, "the loaded engine holds no lease on %s", c.resource)
		return
	}
	if !c.forceYield {
		c.set(caseYield, engineIncomplete, "the loaded engine holds lease %s on %s; --yield=false skipped the yield, which asks every holder of %s on check's own runtime for it",
			before, c.resource, c.resource)
		return
	}
	tree, _ := c.engineProcesses()
	for pid, started := range tree {
		c.enginePIDs[pid] = started
	}
	if err := c.permit(c.self, resourceservice.ActionHold, c.resource); err != nil {
		c.set(caseYield, engineIncomplete, "the rule for this command: %v", err)
		return
	}
	leases, err := c.machine.ResolveResourceLeases(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(caseYield, engineIncomplete, "the runtime's leases: %v", err)
		return
	}
	table, err := c.machine.ResolveResourceTable(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(caseYield, engineIncomplete, "the resource table: %v", err)
		return
	}
	state, err := table.HoldersContext(ctx, c.resource, true)
	if err != nil {
		c.set(caseYield, engineIncomplete, "the resource table: %v", err)
		return
	}
	// More than is free while the engine holds its grant, and no more than
	// its yield frees: the lease service plans an eviction by the holders'
	// grants (RES-L9), so the first ask is what the measured holders leave
	// free plus half the engine's grant. Then the pool the lease service
	// decides by, the machine's memory, or the capacity the instrument
	// reports, largest first (RES-L2).
	var amounts []int64
	engineHeld := heldBy(state, before)
	grant := grantOf(state, before)
	if fits := state.Capacity - state.Held + grant/2; state.Capacity > 0 && grant > 0 && fits > 0 {
		amounts = append(amounts, fits)
	}
	amounts = append(amounts, instrument.MachineMemory())
	if state.Capacity > 0 && state.Capacity != instrument.MachineMemory() {
		amounts = append(amounts, state.Capacity)
	}
	// The yield is the engine's stop and its lease's release, watched from
	// the ask on, and counted only before the idle unload could stop it:
	// modelhostd unloads an engine no call used for engineCheckIdle,
	// counted from the call just made.
	idleFrom := c.lastCall.Add(engineCheckIdle)
	var releasedAt, stoppedAt time.Time
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for (releasedAt.IsZero() || stoppedAt.IsZero()) && time.Now().Before(idleFrom.Add(5*time.Second)) && ctx.Err() == nil {
			if lease, err := c.engineLease(ctx); releasedAt.IsZero() && err == nil && lease != before {
				releasedAt = time.Now()
			}
			alive, err := c.engineProcesses()
			if stoppedAt.IsZero() && err == nil && !slices.ContainsFunc(keys(tree), func(pid int) bool { _, in := alive[pid]; return in }) {
				stoppedAt = time.Now()
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()
	answer, outcomes := "", []string{}
	for _, amount := range amounts {
		result, err := leases.AcquireContext(ctx, c.resource, amount, time.Minute)
		if err != nil {
			c.set(caseYield, engineIncomplete, "acquire %s: %v", c.resource, err)
			return
		}
		if result.Lease != nil {
			//unchecked: the lease expires unrenewed; the report stands
			_, _ = leases.ReleaseContext(ctx, result.Lease.ID)
		}
		outcomes = append(outcomes, fmt.Sprintf("%d bytes: %s", amount, result.Outcome))
		for _, row := range result.Asked {
			if identity.SameSubjectProgram(row.Holder, c.modelhost) {
				answer = row.Answer
			}
		}
		if answer != "" {
			break
		}
	}
	if answer == "" {
		c.set(caseYield, engineIncomplete, "asking for %s asked no modelhostd (%s); %s reads capacity %d, held %d, the engine %d under a grant of %d", c.resource, strings.Join(outcomes, "; "),
			state.Instrument, state.Capacity, state.Held, engineHeld, grant)
		return
	}
	if answer != resourceservice.AnswerYielded && answer != resourceservice.AnswerUnanswered {
		c.set(caseYield, engineFail, "modelhostd answered %q when asked for %s", answer, c.resource)
		return
	}
	// The lease service reads unanswered when its instrument sees no memory
	// leave, as for an engine holding a few megabytes (RES-L3); the stop and
	// the release are the engine's yield either way.
	<-watched
	released := !releasedAt.IsZero() && releasedAt.Before(idleFrom)
	stopped := !stoppedAt.IsZero() && stoppedAt.Before(idleFrom)
	if !released || !stopped {
		c.set(caseYield, engineFail, "asked for %s, the lease service read modelhostd %s; within %s of the last call the lease was released %v and the engine stopped %v",
			c.resource, answer, engineCheckIdle, released, stopped)
		return
	}
	if _, _, err := c.chat(ctx, "Are you back?"); err != nil {
		c.set(caseYield, engineFail, "the engine yielded, and the next call failed: %v", err)
		return
	}
	after, err := c.engineLease(ctx)
	if err != nil || after == "" || after == before {
		c.set(caseYield, engineFail, "the engine yielded and answered again without a new lease on %s (%v)", c.resource, err)
		return
	}
	c.set(caseYield, enginePass, "the loaded engine held lease %s on %s, %d bytes measured by %s; asked for %s, the engine stopped and its lease was released (the lease service read %s), and the next call loaded it again under lease %s",
		before, c.resource, engineHeld, state.Instrument, c.resource, answer, after)
}

// heldBy is the verified bytes the rows crediting lease hold in state.
func heldBy(state resourceclient.ResourceState, lease string) int64 {
	var held int64
	for _, row := range state.Holders {
		if row.Evidence == resourceclient.EvidenceVerified && row.Lease == lease {
			held += row.Amount
		}
	}
	return held
}

// grantOf is the amount lease grants, from its holder's claimed row.
func grantOf(state resourceclient.ResourceState, lease string) int64 {
	for _, row := range state.Holders {
		if row.Evidence == resourceclient.EvidenceClaimed && row.Lease == lease {
			return row.Amount
		}
	}
	return 0
}

func keys(m map[int]time.Time) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// exitRecord is the exit record case: modelhost's "engine exit" record of
// an engine process the check saw (MODELHOST-E1), read through the
// runtime's logs. With no yield it waits for the idle unload.
func (c *engineCheck) exitRecord() {
	if len(c.enginePIDs) == 0 {
		return
	}
	deadline := time.Now().Add(30 * time.Second)
	if !c.passed(caseYield) {
		deadline = c.lastCall.Add(engineCheckIdle + 45*time.Second)
	}
	var last error
	var records []logwire.Record
	// The memory ring's end is fixed before each full read, and the wait
	// after it answers as soon as modelhostd writes past that end.
	cursor := ""
	for {
		ctx, done := c.w.call()
		var err error
		if cursor == "" {
			cursor, err = c.modelhostRecordAfter(ctx, "end", 0)
		}
		if err == nil {
			records, err = c.modelhostRecords(ctx)
		}
		done()
		last = err
		for _, r := range records {
			msg, attrs := recordFields(r)
			pid, _ := strconv.Atoi(attrs["pid"])
			if _, seen := c.enginePIDs[pid]; seen && msg == "engine exit" && attrs["engine"] == c.manifest.Name {
				c.set(caseExit, enginePass, "modelhostd recorded engine exit of %s pid %d: %s, after %s ms (record at %s)",
					c.manifest.Name, pid, attrs["end"], attrs["runtime_ms"], r.Time)
				return
			}
		}
		if time.Now().After(deadline) || c.w.ctx.Err() != nil {
			break
		}
		if cursor == "" {
			// A runtime without a memory ring offers no wait: read again.
			select {
			case <-c.w.ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		wait := max(min(time.Until(deadline), watch.MaxWait), 0)
		waiting, done := context.WithTimeout(c.w.ctx, wait+callBudget)
		next, err := c.modelhostRecordAfter(waiting, cursor, wait)
		done()
		if err != nil {
			last = err
		}
		cursor = next
	}
	if last != nil {
		c.set(caseExit, engineIncomplete, "modelhostd's records were not read: %v", last)
		return
	}
	c.set(caseExit, engineFail, "no engine exit record of %s (%s) by %s (%s)", c.manifest.Name, pidList(c.enginePIDs), deadline.Format(time.RFC3339), recordsSeen(records))
}

// recordsSeen names the records a case read, for its reason.
func recordsSeen(records []logwire.Record) string {
	seen := map[string]int{}
	var order []string
	for _, r := range records {
		if seen[r.Msg] == 0 {
			order = append(order, r.Msg)
		}
		seen[r.Msg]++
	}
	words := make([]string, len(order))
	for i, msg := range order {
		words[i] = fmt.Sprintf("%q x%d", msg, seen[msg])
	}
	return fmt.Sprintf("read %d records of modelhostd: %s", len(records), strings.Join(words, ", "))
}

// recordFields is a record's message and attributes. A provider whose
// logging did not reach the runtime writes its records as text lines on
// standard error, which the runtime keeps as the provider's records, one
// line each: key=value pairs in log/slog's text form. Such a line is read
// back into its message and attributes.
func recordFields(r logwire.Record) (string, map[string]string) {
	if !strings.HasPrefix(r.Msg, "time=") || !strings.Contains(r.Msg, " msg=") {
		return r.Msg, r.Attrs
	}
	attrs := map[string]string{}
	for rest := r.Msg; rest != ""; {
		rest = strings.TrimLeft(rest, " ")
		key, value, found := strings.Cut(rest, "=")
		if !found || key == "" || strings.ContainsAny(key, " \"") {
			break
		}
		if strings.HasPrefix(value, "\"") {
			end := 1
			for end < len(value) && value[end] != '"' {
				if value[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(value) {
				break
			}
			unquoted, err := strconv.Unquote(value[:end+1])
			if err != nil {
				break
			}
			attrs[key], rest = unquoted, value[end+1:]
			continue
		}
		word, after, _ := strings.Cut(value, " ")
		attrs[key], rest = word, after
	}
	msg := attrs["msg"]
	delete(attrs, "msg")
	return msg, attrs
}

// boolOrder is 1 for true and 0 for false.
func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}
