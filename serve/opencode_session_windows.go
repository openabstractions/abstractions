//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
)

// openCodeFolderWait is how long the person has to answer one folder
// question before the request reads as expired.
const openCodeFolderWait = 10 * time.Minute

// openCodeFolderRequests bounds the folder requests of one launch.
const openCodeFolderRequests = 32

// openCodeFolderRequest is one folder the plugin asked for during a launch:
// the folder, its file identity when asked, and the question about it.
type openCodeFolderRequest struct {
	request    projectwire.ProjectRequest
	folder     string
	question   asksclient.ApplicationQuestion
	questionID string
	created    time.Time
	expires    time.Time
	outcome    projectwire.ProjectOutcome
	message    string
}

// openCodeBoxSession is one launch of OpenCode in its box: the box, the
// program running in it, and the folder requests its plugin made.
type openCodeBoxSession struct {
	mu        sync.Mutex
	ctx       context.Context
	account   string
	owner     string
	launchID  string
	programID string
	// authority holds the paths no folder of the box may overlap beside the
	// box's own protected paths: the installation and the plugin package.
	authority []string
	box       *box.Session
	questions *asksclient.Client
	operator  *asksclient.Operator
	process   *supervision.Process
	started   chan struct{}
	requests  map[string]*openCodeFolderRequest
}

// openCodeWriteRecord replaces a guest config file with indented JSON through
// the atomic state owner. Its lock file sits beside the file.
func openCodeWriteRecord(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return cas.Change(path, func([]byte) ([]byte, error) { return append(raw, '\n'), nil })
}

// authorize admits a call from a process of this launch's box only: this
// account, the box's container, the installed OpenCode program, and a
// process of the job the launcher started.
func (s *openCodeBoxSession) authorize(call *listen.FramedCall) error {
	peer, err := call.Peer()
	if err != nil {
		return err
	}
	subject, err := identity.SubjectOf(peer, identity.Need{User: identity.ProofKernel})
	if err != nil {
		return err
	}
	user, err := peer.User.AtLeast(identity.ProofKernel)
	if err != nil {
		return err
	}
	process, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil {
		return err
	}
	program, err := peer.Path.AtLeast(identity.ProofBound)
	if err != nil {
		return err
	}
	if subject.AccountKind != "windows" || subject.Account != s.account || process.Recycled || process.StartTime.IsZero() {
		return errors.New("OpenCode: native account/process instance refused")
	}
	if user.Container.Kind != "appcontainer" || user.Container.ID != s.box.SID() {
		return errors.New("OpenCode: only a process in this launch's box may ask for a folder")
	}
	id, err := identity.FileKey(program)
	if err != nil || id != s.programID {
		return errors.Join(errors.New("OpenCode: installed native program identity required"), err)
	}
	select {
	case <-s.started:
	case <-call.WaitContext().Done():
		return errors.New("OpenCode: no contained job owns this request")
	}
	s.mu.Lock()
	owned := s.process
	s.mu.Unlock()
	if owned == nil {
		return errors.New("OpenCode: no contained job owns this request")
	}
	inJob, err := owned.Contains(process.PID, process.StartTime)
	if err != nil || !inJob {
		return errors.Join(errors.New("OpenCode: current native job membership required"), err)
	}
	return nil
}

type openCodeProjectCall struct {
	session *openCodeBoxSession
	call    *listen.FramedCall
}

// boxFolderHold bounds how long one RequestProject call holds a pending
// request on its question's Observe, the asks wait limit. The plugin's call
// budget covers it.
const boxFolderHold = 30 * time.Second

// RequestProject asks the person to give the box one more folder
// (box.folder.change) and gives it on the person's Allow, at once, with no
// restart (KIT-S8). A pending request is held on the question's Observe; the
// plugin calls again when a hold ends pending.
func (c openCodeProjectCall) RequestProject(request projectwire.ProjectRequest) (projectwire.ProjectReceipt, error) {
	s := c.session
	if err := s.authorize(c.call); err != nil {
		return projectwire.ProjectReceipt{}, err
	}
	if !openCodeWord(request.RequestKey) || !openCodeWord(request.SessionID) || !openCodeWord(request.MessageID) {
		return projectwire.ProjectReceipt{}, errors.New("OpenCode: a bounded request key and the actual conversation and message identity are required")
	}
	if !filepath.IsAbs(request.Folder) || identity.LocalPath(request.Folder) != nil {
		return projectwire.ProjectReceipt{}, errors.New("OpenCode: an absolute existing local folder is required")
	}
	ctx := c.call.WaitContext()
	s.mu.Lock()
	r := s.requests[request.RequestKey]
	if r != nil && r.request != request {
		s.mu.Unlock()
		return projectwire.ProjectReceipt{Outcome: projectwire.ProjectOutcomeConflict, RequestKey: request.RequestKey,
			Message: openCodeProjectMessage(projectwire.ProjectOutcomeConflict, "")}, nil
	}
	if r == nil {
		if len(s.requests) >= openCodeFolderRequests {
			s.mu.Unlock()
			return projectwire.ProjectReceipt{Outcome: projectwire.ProjectOutcomeUnavailable, RequestKey: request.RequestKey,
				Message: "This launch's folder request limit was reached. Access has not changed."}, nil
		}
		// The 0.8.x session record reaches the runtime's box.folder.change
		// grant, which a box now asks for itself.
		complain("opencode open: a 0.8.x plugin asked for", request.Folder, "through the session record; the runtime's box.folder.change gives it")
		r = s.newRequest(ctx, request)
		s.requests[request.RequestKey] = r
	}
	pending := r.outcome == projectwire.ProjectOutcomePending
	s.mu.Unlock()
	if pending {
		s.await(ctx, r)
	}
	if err := c.call.Recheck(); err != nil {
		return projectwire.ProjectReceipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return projectwire.ProjectReceipt{Outcome: r.outcome, RequestKey: r.request.RequestKey, QuestionID: r.questionID, Message: r.message}, nil
}

// await holds a pending request on its question's Observe, without the
// session lock, and settles what the Observe returns. A hold that ends with
// the call leaves the request pending for the plugin's next call.
func (s *openCodeBoxSession) await(ctx context.Context, r *openCodeFolderRequest) {
	s.mu.Lock()
	if r.outcome != projectwire.ProjectOutcomePending {
		s.mu.Unlock()
		return
	}
	left := time.Until(r.expires)
	if left <= 0 {
		r.settle(projectwire.ProjectOutcomeExpired, "")
		s.mu.Unlock()
		return
	}
	key := r.question.RequestKey
	s.mu.Unlock()
	call, cancel := context.WithDeadline(ctx, r.expires)
	observation, err := s.questions.ObserveContext(call, key, min(boxFolderHold, left).Milliseconds())
	cancel()
	if err != nil && ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.outcome == projectwire.ProjectOutcomePending {
		s.settleObservation(ctx, r, observation, err)
	}
}

// settle records a request's outcome with its sentence, or with why, for an
// unavailable one.
func (r *openCodeFolderRequest) settle(outcome projectwire.ProjectOutcome, why string) {
	r.outcome, r.message = outcome, openCodeProjectMessage(outcome, r.folder)
	if why != "" {
		r.message = why
	}
}

// newRequest checks the folder, gives it at once when the box already
// reaches it, and else asks the person about it.
func (s *openCodeBoxSession) newRequest(ctx context.Context, request projectwire.ProjectRequest) *openCodeFolderRequest {
	r := &openCodeFolderRequest{request: request, folder: identity.CanonicalProgramPath(filepath.Clean(request.Folder))}
	refuse := func(err error) *openCodeFolderRequest {
		r.settle(projectwire.ProjectOutcomeUnavailable, fmt.Sprintf("OpenCode cannot be given %s: %v. Access has not changed.", r.folder, err))
		return r
	}
	stat, err := os.Lstat(r.folder)
	if err != nil {
		return refuse(err)
	}
	if !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return refuse(errors.New("it is not a plain folder"))
	}
	if err := rejectBoxAuthorityOverlap("OpenCode", r.folder, s.authority); err != nil {
		return refuse(err)
	}
	if reached, err := sandbox.Reaches(r.folder, s.box.SID(), sandbox.Modify); err == nil && reached {
		r.settle(projectwire.ProjectOutcomeGranted, "")
		return r
	}
	if err := s.box.CheckGrant(r.folder, sandbox.Modify); err != nil {
		return refuse(err)
	}
	r.created = time.Now().UTC()
	r.expires = r.created.Add(openCodeFolderWait)
	digest := sha256.Sum256([]byte(s.launchID + "\x00" + request.RequestKey))
	r.question = asksclient.ApplicationQuestion{RequestKey: "opencode-" + hex.EncodeToString(digest[:]), Key: asks.BoxFolderChangeKey,
		Slots: map[string]string{"box": s.box.Box().Subject, "folder": r.folder}}
	call, cancel := context.WithDeadline(ctx, r.expires)
	observation, err := s.questions.AskContext(call, r.question)
	cancel()
	s.settleObservation(ctx, r, observation, err)
	return r
}

// settleObservation records what asking or observing the question found, and
// on an answer verifies it through the operator read before it gives the
// folder. It never answers a question. The caller holds the session lock.
func (s *openCodeBoxSession) settleObservation(ctx context.Context, r *openCodeFolderRequest, observation asksclient.QuestionObservation, err error) {
	if err != nil {
		r.settle(projectwire.ProjectOutcomeUnavailable, "OpenAbstractions could not ask about "+r.folder+": "+err.Error()+". Access has not changed.")
		return
	}
	if answer := observation.Answer; answer != nil {
		if r.questionID != "" && r.questionID != answer.ID {
			r.settle(projectwire.ProjectOutcomeUnavailable, "The folder question changed. Access has not changed.")
			return
		}
		r.questionID = answer.ID
	}
	switch observation.Outcome {
	case asksclient.ObservationOutcomePending:
		r.settle(projectwire.ProjectOutcomePending, "")
		return
	case asksclient.ObservationOutcomeAnswered:
	case asksclient.ObservationOutcomeUnavailable:
		if r.questionID != "" {
			r.settle(projectwire.ProjectOutcomeUnavailable, "OpenCode could not be given "+r.folder+". Access has not changed.")
			return
		}
		fallthrough
	default:
		r.settle(projectwire.ProjectOutcomeUnavailable, "OpenAbstractions did not ask about "+r.folder+" ("+observation.Outcome.String()+"). Access has not changed.")
		return
	}
	content, err := s.operator.ReadQuestionContentContext(ctx, r.questionID)
	if err != nil {
		r.settle(projectwire.ProjectOutcomeUnavailable, "The answer about "+r.folder+" could not be read: "+err.Error()+". Access has not changed.")
		return
	}
	if !allowedBoxFolder(content, r.questionID, s.owner, s.box.Box().Subject, r.folder, r.created, r.expires, time.Now().UTC()) {
		if !time.Now().Before(r.expires) {
			r.settle(projectwire.ProjectOutcomeExpired, "")
		} else {
			r.settle(projectwire.ProjectOutcomeDenied, "")
		}
		return
	}
	// The runtime gave the folder the person allowed, still of the identity
	// it pinned when it was asked, before this read of the answer returned
	// (box.folder.change); the plugin hears granted once the box reaches it.
	if reached, err := sandbox.Reaches(r.folder, s.box.SID(), sandbox.Modify); err != nil || !reached {
		r.settle(projectwire.ProjectOutcomeUnavailable, "OpenCode could not be given "+r.folder+". Access has not changed.")
		return
	}
	r.settle(projectwire.ProjectOutcomeGranted, "")
}

// AcknowledgeReceipt belongs to the retired close-and-reopen flow: a folder
// is given while the app runs, and nothing waits for a receipt.
func (c openCodeProjectCall) AcknowledgeReceipt(completion projectwire.ProjectCompletion) (projectwire.ProjectReceipt, error) {
	if err := c.session.authorize(c.call); err != nil {
		return projectwire.ProjectReceipt{}, err
	}
	return projectwire.ProjectReceipt{Outcome: projectwire.ProjectOutcomeUnavailable, RequestKey: completion.RequestKey,
		Message: "A folder is given while OpenCode runs; there is no receipt to acknowledge."}, nil
}

// listen serves the plugin's SessionProject and SessionMessages leaves on
// endpoint to the box's container alone. A call may wait for the person or
// for up to openCodeCallBound and ends earlier when its caller does.
func (s *openCodeBoxSession) listen(endpoint string) (func() error, error) {
	sid := s.box.SID()
	release, err := listen.ConfigureAdmission([]string{endpoint}, []string{sid})
	if err != nil {
		return nil, err
	}
	restore, err := identity.AdmitServerQueries(sid)
	if err != nil {
		release()
		return nil, err
	}
	listener, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		release()
		return nil, errors.Join(err, restore())
	}
	listener = listen.Sessions(listener, listen.SessionOptions{MaxSessions: 8})
	ctx, cancel := context.WithCancel(s.ctx)
	var workers sync.WaitGroup
	slots := listen.NewCallAdmission(8)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			done, admitted := slots.Take(conn)
			if !admitted {
				continue
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer done()
				bounded, cancel := context.WithTimeout(ctx, openCodeCallBound)
				defer cancel()
				call, err := listen.ReceiveFramed(bounded, conn, listen.Program, openCodeCallFrame)
				if err != nil {
					return
				}
				defer call.Close()
				if err := s.authorize(call); err != nil {
					return
				}
				frame, err := projectwire.ServeEndpoint(call.Frame, "openabstractions", "",
					&projectwire.SessionProjectDispatcher{Handler: openCodeProjectCall{session: s, call: call}})
				if err == nil {
					_ = call.Reply(frame)
				}
			}()
		}
	}()
	return closeSessionAdmission(func() error {
		cancel()
		err := listener.Close()
		<-acceptDone
		workers.Wait()
		return err
	}, restore, release), nil
}

// Stop and join every listener/call before ending either admission. A failed
// query-lease restoration retains its callback for the next explicit close.
func closeSessionAdmission(stop, restore func() error, release func()) func() error {
	var mu sync.Mutex
	var stopped, restored, released bool
	var stopErr error
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			stopErr = stop()
			stopped = true
		}
		var restoreErr error
		if !restored {
			restoreErr = restore()
			restored = restoreErr == nil
		}
		if !released {
			release()
			released = true
		}
		return errors.Join(stopErr, restoreErr)
	}
}

// openCodeGuestEnvironment is OpenCode's environment in its box: the box's
// own (box.Environment over base, with its home folders under home),
// OpenCode's XDG folders and generated config under home, and the session
// variables the plugin reads. The generated config is the installed one
// with the OA provider and plugin pointing at the installed plugin and the
// selected runtime.
func openCodeGuestEnvironment(ctx context.Context, installed *installedOpenCode, home string, base []string, endpoint, ownerProgram, account, launchID string, runtime bootstrap.Selection) ([]string, error) {
	for _, name := range []string{"config", "data", "state", "cache", "temp", "local", "home", "roaming"} {
		if err := os.MkdirAll(filepath.Join(home, name), 0700); err != nil {
			return nil, err
		}
	}
	raw, err := os.ReadFile(installed.Config)
	if err != nil {
		return nil, err
	}
	var configuration map[string]any
	if err := json.Unmarshal(raw, &configuration); err != nil {
		return nil, err
	}
	providers, ok := configuration["provider"].(map[string]any)
	if !ok {
		return nil, errors.New("OpenCode: installed OA provider configuration required")
	}
	var ownProviders []string
	for id, value := range providers {
		provider, ok := value.(map[string]any)
		if !ok {
			continue
		}
		npm, _ := provider["npm"].(string)
		if !openCodeCompatibleProvider(npm) {
			continue
		}
		provider["npm"] = openCodeFileURL(filepath.Join(installed.Plugin, "index.js"))
		options, _ := provider["options"].(map[string]any)
		if options == nil {
			options = map[string]any{}
			provider["options"] = options
		}
		options["runtimeEndpoint"] = runtime.Endpoint
		options["server"] = map[string]any{"principalKind": 1, "principal": runtime.Server.Principal.SID, "program": runtime.Server.Program}
		ownProviders = append(ownProviders, id)
	}
	if len(ownProviders) == 0 {
		return nil, errors.New("OpenCode: configured OA provider was not found")
	}
	var plugins []any
	if existing, ok := configuration["plugin"].([]any); ok {
		for _, entry := range existing {
			raw, err := json.Marshal(entry)
			if err != nil {
				return nil, err
			}
			name, _, err := openCodePluginEntry(raw)
			if err != nil {
				return nil, err
			}
			if !openCodeRegisteredAdapter(name, "./server") {
				plugins = append(plugins, entry)
			}
		}
	}
	for _, id := range ownProviders {
		plugins = append(plugins, []any{installed.Plugin, map[string]string{"providerId": id}})
	}
	configuration["plugin"] = plugins
	config := filepath.Join(home, "config", "opencode.json")
	if err := openCodeWriteRecord(config, configuration); err != nil {
		return nil, err
	}
	// The guest reads its dependency roster in the folder named by its config.
	if _, err := seedGuestDependencies(ctx, strings.TrimSuffix(config, filepath.Ext(config)), pluginPackageRoot(installed.Plugin),
		filepath.Join(installed.Plugin, "package.json")); err != nil {
		return nil, err
	}
	env := box.Environment(base, home)
	env = append(env, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"OPENCODE_CONFIG="+config, "OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_MODELS_FETCH=1",
		// The box has no network. OpenCode's npm installer (every config
		// folder, including a project's .opencode, and every named plugin)
		// retries each refused registry connection for about 70 s before
		// plugins load. Offline, it fails at once from its own cache.
		"npm_config_offline=true",
		"SHELL="+filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
		"OA_OPENCODE_SESSION_ENDPOINT="+endpoint, "OA_OPENCODE_SESSION_PROGRAM="+ownerProgram,
		"OA_OPENCODE_SESSION_ACCOUNT="+account, "OA_OPENCODE_SESSION_ID="+launchID,
		"OA_OPENCODE_RUNTIME_PROGRAM="+runtime.Server.Program, "OA_OPENCODE_RUNTIME_ACCOUNT="+runtime.Server.Principal.SID,
		"OA_OPENCODE_MESSAGES_ENDPOINT="+openCodeMessagesEndpoint(runtime.Endpoint))
	return env, nil
}

// sandboxInstallation is the official program, plugin and config the person
// or the adopter's launcher named. Discovery of the official installer's paths
// belongs to the adopter (adopters/<app>/).
func sandboxInstallation(options openCodeSessionOptions) (*installedOpenCode, error) {
	given, err := checkGivenInstall(options.program, options.plugin, options.config, os.Stat)
	if err != nil {
		return nil, err
	}
	installed := &installedOpenCode{Program: identity.CanonicalProgramPath(given.Program),
		Plugin: identity.CanonicalProgramPath(given.Plugin), Config: identity.CanonicalProgramPath(given.Config)}
	installed.Root = filepath.Dir(installed.Program)
	for _, path := range []string{installed.Program, installed.Plugin, installed.Config} {
		if identity.LocalPath(path) != nil {
			return nil, errors.New("sandbox: local official installation paths required")
		}
	}
	if err := programfiles.CheckPlainPath(installed.Program); err != nil {
		return nil, err
	}
	if installed.ProgramID, err = identity.FileKey(installed.Program); err != nil {
		return nil, err
	}
	return installed, nil
}

// retireFixedOpenCodeProfile removes the fixed oa.app.opencode profile of
// earlier releases at OpenCode's box launch (KIT-S7, box admission ruling
// §1): the kit removal restores every access list its manifest recorded and
// deletes the profile (KIT-S5); with no manifest, a profile left behind is
// deleted. A removal that fails leaves the profile for the next launch to
// retry and says so; the box starts either way, and the runtime admits the
// fixed profile nowhere.
func retireFixedOpenCodeProfile(state string, diagnostics io.Writer) {
	say := func(format string, args ...any) {
		//unchecked: a diagnostic line is advice; the launch goes on
		fmt.Fprintf(diagnostics, format+"\n", args...)
	}
	manifest := filepath.Join(openCodeAuthorityDir(state), "sandbox.json")
	if _, err := os.Lstat(manifest); err == nil {
		removal, err := sandbox.Remove(manifest, false)
		if err != nil {
			say("The earlier OpenCode sandbox could not be removed yet (%v); the next start tries again.", err)
			return
		}
		say("Removed the earlier OpenCode sandbox and restored every access list it changed.")
		for _, changed := range removal.Changed {
			say("The access list of %s was changed by someone else since the earlier sandbox granted it; it keeps that change.", changed)
		}
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		say("The earlier OpenCode sandbox's record could not be read (%v); the next start tries again.", err)
		return
	}
	profile, err := sandbox.ApplicationProfileName("opencode", "")
	if err != nil {
		return
	}
	sid, err := sandbox.ProfileSID(profile)
	if err != nil || !sandbox.ProfileExists(sid) {
		return
	}
	if err := sandbox.DeleteProfile(profile); err != nil {
		say("The earlier OpenCode sandbox could not be removed yet (%v); the next start tries again.", err)
		return
	}
	say("Removed the earlier OpenCode sandbox.")
}

// startOpenCodeSession is the 0.8.x launcher's `opencode open`: the
// generic box launch (box open) with OpenCode's settings, which a 0.8.x
// plugin's launcher names as its program, plugin and config, and the session
// record a 0.8.x plugin calls (ruling 2026-12-05 batch 2, item 7(b) as
// amended: the session record stays for 0.8.x plugins).
func startOpenCodeSession(options openCodeSessionOptions, output, diagnostics io.Writer) error {
	installed, err := sandboxInstallation(options)
	if err != nil {
		return err
	}
	project := identity.CanonicalProgramPath(filepath.Clean(options.project))
	args := []string{project}
	if options.conversation != "" {
		args = append(args, "--session", options.conversation)
	}
	relaunch := []string{"opencode", "open"}
	for _, pair := range [][2]string{{"--project", options.project}, {"--session", options.conversation}, {"--state-dir", options.state}, {"--endpoint", options.endpoint}, {"--runtime-program", options.runtimeProgram}, {"--program", options.program}, {"--plugin", options.plugin}, {"--config", options.config}} {
		if pair[1] != "" {
			relaunch = append(relaunch, pair[0], pair[1])
		}
	}
	if !options.newWindow {
		complain("opencode open: the 0.8.x OpenCode launcher starts box open opencode with OpenCode's settings")
	}
	return startBoxLaunch(boxLaunch{app: openCodeBoxApplication, title: "OpenCode", workspace: project, program: installed.Program, args: args,
		readExecute: []string{pluginPackageRoot(installed.Plugin)}, state: options.state, endpoint: options.endpoint, runtimeProgram: options.runtimeProgram,
		newWindow: options.newWindow, relaunch: relaunch, protected: []string{installed.Config},
		prepare: func(state string) { retireFixedOpenCodeProfile(state, diagnostics) },
		guest: func(ctx context.Context, base []string, values boxValues) ([]string, error) {
			runtime := bootstrap.Selection{Endpoint: values.RuntimeEndpoint, Server: listen.ServerExpectation{
				Principal: identity.User{Kind: "windows", SID: values.RuntimeAccount}, Program: values.RuntimeProgram}}
			return openCodeGuestEnvironment(ctx, installed, values.Home, base, openCodeSessionEndpoint(values.Launch), values.Launcher, values.Account, values.Launch, runtime)
		},
		attach: attachOpenCodeSession,
	}, output, diagnostics)
}

// openCodeSessionEndpoint is the pipe a launch serves its session record on.
func openCodeSessionEndpoint(launch string) string { return `\\.\pipe\oa-opencode-session-` + launch }

// attachOpenCodeSession serves the 0.8.x session record to the box's
// container from before the app starts until it ends. The record is a
// compatibility path (ruling 2026-12-05 batch 2 addendum A3): it keeps no
// state of its own and gives no folder; it reads the person's answer to the
// box's box.folder.change question and whether the box reaches the folder.
// A record that cannot be served fails open: the app starts without it, a
// 0.8.x plugin's folder request finds no record, and one log line says why.
func attachOpenCodeSession(ctx context.Context, opened boxOpened) (func(*supervision.Process), func() error, error) {
	started, closeRecord, err := serveSessionRecord(ctx, opened)
	if err != nil {
		complain("box open: the 0.8.x session record is not served (" + err.Error() + "); the app starts without it")
		return func(*supervision.Process) {}, func() error { return nil }, nil
	}
	return started, closeRecord, nil
}

// serveSessionRecord opens the session record's endpoint for one launch.
func serveSessionRecord(ctx context.Context, opened boxOpened) (func(*supervision.Process), func() error, error) {
	programID, err := identity.FileKey(opened.program)
	if err != nil {
		return nil, nil, err
	}
	machine := client.NewVerified(opened.selection.Endpoint, opened.selection.Server)
	binding, err := machine.ResolveService(ctx, client.AsksApplicationContract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, nil, err
	}
	// Each question call is dated by its folder request's own expiry.
	waiting := binding.Transport()
	operator, err := machine.ResolveAsksOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, nil, err
	}
	s := &openCodeBoxSession{ctx: ctx, account: opened.values.Account, owner: opened.values.Launcher, launchID: opened.values.Launch,
		programID: programID, authority: opened.authority, box: opened.session, questions: asksclient.NewWithTransport(waiting),
		operator: operator, started: make(chan struct{}), requests: map[string]*openCodeFolderRequest{}}
	closeEndpoint, err := s.listen(openCodeSessionEndpoint(opened.values.Launch))
	if err != nil {
		return nil, nil, err
	}
	return func(process *supervision.Process) {
		s.mu.Lock()
		s.process = process
		s.mu.Unlock()
		close(s.started)
	}, closeEndpoint, nil
}
