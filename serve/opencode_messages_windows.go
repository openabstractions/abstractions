//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
	projectwire "github.com/openabstractions/abstractions/serve/go/opencode/session"
	"golang.org/x/sys/windows"
)

// The runtime serves one fixed messaging helper per open vendor chat.
// openCodeChatHelpers bounds the helpers one launch keeps, one per chat: the
// bound the plugin kept for its own helpers.
const openCodeChatHelpers = 32

// openCodeCallBound bounds one call on the launcher's session endpoint. A
// messaging call ends earlier when its caller ends it.
const openCodeCallBound = 2 * time.Minute

// openCodeCallFrame bounds one request frame on the session endpoint: the
// largest MessagesCall, about 262 KiB of arguments, with its envelope.
const openCodeCallFrame = 320 << 10

// openCodeChatStarts bounds the chats one launch starts a helper for.
const openCodeChatStarts = 256

// openCodeResultBound is the largest helper result a reply carries
// (MessagesReply.result).
const openCodeResultBound = 983040

// openCodeMessagingTools are the helper tools a box reaches: OA messaging and
// the plugin's host chat start. Every other helper tool acts as OpenCode
// outside the box (asks answers, applications, the API, inference, jobs,
// pictures and video) and is refused; the box reaches those services as its
// own subject.
var openCodeMessagingTools = map[string]bool{
	"oa_opencode_session_start":      true,
	"oa_messages_inbox_open":         true,
	"oa_messages_inboxes_list":       true,
	"oa_messages_prepare":            true,
	"oa_messages_reply":              true,
	"oa_messages_request_access":     true,
	"oa_messages_request_full_tools": true,
	"oa_messages_send":               true,
	"oa_messages_wait":               true,
	"oa_messages_watch":              true,
}

// openCodeHelperEnvironmentNames are the person's variables a helper starts
// with, the set the plugin gave the helpers it started.
var openCodeHelperEnvironmentNames = []string{"APPDATA", "COMSPEC", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PATHEXT",
	"PROGRAMDATA", "SYSTEMROOT", "TEMP", "TMP", "USERDOMAIN", "USERNAME", "USERPROFILE", "WINDIR"}

// openCodeHelperFixture is a test seam: variables a test adds to every
// helper so a fixture helper reaches its isolated runtime.
var openCodeHelperFixture []string

// openCodeHelperName is the file name of an enrolled OpenCode helper.
var openCodeHelperName = regexp.MustCompile(`(?i)^oa-opencode-integration(?:-[0-9a-f]{64})?\.exe$`)

// openCodeMessaging owns the helpers for one verified box occurrence.
type openCodeMessaging struct {
	ctx           context.Context
	cancel        context.CancelFunc
	directory     *applicationDirectory
	output        *openCodeHelperOutput
	record        func(context.Context, *openCodeHelperJob, applicationAgentImage, *openCodeChatHelper) (func(), error)
	holdOpen      func(context.Context, applicationAgentImage, string) (func(), error)
	checkOpen     func(context.Context, *openCodeChatHelper) error
	mu            sync.Mutex
	chats         map[string]*openCodeChatHelper
	live, started int
	closed        bool
	tasks         sync.WaitGroup
}

func newOpenCodeMessaging(parent context.Context, d *applicationDirectory, output *openCodeHelperOutput, record func(context.Context, *openCodeHelperJob, applicationAgentImage, *openCodeChatHelper) (func(), error)) *openCodeMessaging {
	ctx, cancel := context.WithCancel(parent)
	return &openCodeMessaging{ctx: ctx, cancel: cancel, directory: d, output: output,
		record: record, chats: map[string]*openCodeChatHelper{}}
}

func openCodeMessagesReply(outcome projectwire.MessagesOutcome, message string) projectwire.MessagesReply {
	return projectwire.MessagesReply{Outcome: outcome, Result: "{}", Message: message}
}

// openCodeEnrollment reads the runtime's own verified kept image. The box
// supplies no input to the lookup and Connect never presents or starts.
func openCodeEnrollment(ctx context.Context, d *applicationDirectory) (applicationAgentImage, projectwire.MessagesReply) {
	var image applicationAgentImage
	enrolled := d.currentAgentEnrollmentVerified(ctx, openCodeMessagingApplication, &image)
	switch {
	case enrolled.Outcome == applications.OutcomeUnknown:
		return applicationAgentImage{}, openCodeMessagesReply(projectwire.MessagesOutcomeNotConnected, "")
	case enrolled.Outcome != applications.OutcomePage || enrolled.Enrollment == nil:
		return applicationAgentImage{}, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "enrollment")
	case enrolled.Enrollment.State == applications.AgentEnrollmentStatePending:
		return applicationAgentImage{}, openCodeMessagesReply(projectwire.MessagesOutcomeConnectPending, "")
	case enrolled.Enrollment.State != applications.AgentEnrollmentStateEnrolled:
		return applicationAgentImage{}, openCodeMessagesReply(projectwire.MessagesOutcomeNotConnected, "")
	case image.Key == "" || !filepath.IsAbs(image.Program) || identity.LocalPath(image.Program) != nil || !openCodeHelperName.MatchString(filepath.Base(image.Program)):
		return applicationAgentImage{}, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "enrolled_image")
	default:
		return image, openCodeMessagesReply(projectwire.MessagesOutcomeAnswered, "")
	}
}

// checkOpenCodeHelperEnrollment refreshes the person's enrollment and exact
// registration binding. The image verifier reuses only a current file stamp.
//
// A committed change during the read (any Asks Book change or rights edit
// bumps the admission generation) leaves the read unproven, and the check
// reads again. Only a completed read that refuses, or the caller's
// deadline, refuses.
func (d *applicationDirectory) checkOpenCodeHelperEnrollment(ctx context.Context, image applicationAgentImage) error {
	for attempt := 0; attempt < boxedEnrollmentReads; attempt++ {
		generation := d.agentAdmissionGeneration()
		var current applicationAgentImage
		read := d.currentAgentEnrollmentImage(ctx, openCodeMessagingApplication, &current)
		if ctx.Err() != nil || read.Outcome != applications.OutcomePage || read.Enrollment == nil ||
			read.Enrollment.State != applications.AgentEnrollmentStateEnrolled ||
			current.Program != image.Program || current.Binding != image.Binding || current.Key != image.Key {
			return errPresenceCallerRefused
		}
		if d.agentAdmissionGeneration() == generation {
			return nil
		}
	}
	return errPresenceCallerRefused
}

// boxedEnrollmentReads bounds the re-reads of one enrollment check under
// continuous admission changes.
const boxedEnrollmentReads = 8

// openCodeHelperEnvironment starts with values fixed by the runtime and
// adds the person's named variables. The Windows supervisor passes the
// environment block directly, so each name has one value. Fixture values
// stand in for inherited values and cannot override fixed ones.
func openCodeHelperEnvironment(base, extra []string) []string {
	var env []string
	added := make(map[string]bool)
	add := func(name, entry string) {
		key := strings.ToUpper(name)
		if !added[key] {
			added[key] = true
			env = append(env, entry)
		}
	}
	for _, fixed := range [][]string{extra, openCodeHelperFixture} {
		for _, entry := range fixed {
			if name, _, found := strings.Cut(entry, "="); found && name != "" {
				add(name, entry)
			}
		}
	}
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		for _, wanted := range openCodeHelperEnvironmentNames {
			if strings.EqualFold(name, wanted) {
				add(name, entry)
				break
			}
		}
	}
	return env
}

// call runs one messaging tool for a chat on its helper.
func (m *openCodeMessaging) call(ctx context.Context, in projectwire.MessagesCall) projectwire.MessagesReply {
	if !openCodeMessagingTools[in.Tool] {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused,
			"This OpenCode box can call the allowed messaging tools.")
	}
	var arguments map[string]json.RawMessage
	if err := json.Unmarshal([]byte(in.Arguments), &arguments); err != nil || arguments == nil {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "A tool's arguments are one JSON object.")
	}
	helper, reply := m.chat(ctx, in.ChatID, false)
	if helper == nil {
		return reply
	}
	if !helper.admitsAdapter(in.AdapterKey) {
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "helper_occurrence")
	}
	if err := m.checkOpen(ctx, helper); err != nil {
		m.drop(helper)
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "retained_chat")
	}
	result, err := helper.request(ctx, "tools/call", map[string]any{"name": in.Tool, "arguments": json.RawMessage(in.Arguments)})
	var failed *openCodeRPCError
	switch {
	case errors.As(err, &failed):
		return openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, fmt.Sprintf("rpc_error %d", failed.Code))
	case errors.Is(err, errOpenCodeHelperEnded):
		m.drop(helper)
		return openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_ended")
	case err != nil:
		return openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "cancelled")
	case len(result) < 2 || len(result) > openCodeResultBound:
		return openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "result_too_large")
	}
	if in.Tool == "oa_messages_send" {
		if access := openCodeSendAccess(result, helper.id); access != nil {
			// The same helper's ordinary tool gate applies S5 to this ask.
			// The person answers through Asks. Send is never replayed here.
			_, _ = helper.request(ctx, "tools/call", map[string]any{"name": "oa_messages_request_access", "arguments": access})
		}
	}
	return projectwire.MessagesReply{Outcome: projectwire.MessagesOutcomeAnswered, Result: string(result)}
}

// First contact comes from a structured permission refusal on this exact
// helper's Send. Text, other refusals, and an already issued Send buy no ask.
func openCodeSendAccess(result json.RawMessage, chat string) *gateway.MessagesAccessInput {
	var received struct {
		Prepared gateway.MessagesPrepareOutput `json:"structuredContent"`
		Failed   bool                          `json:"isError"`
	}
	if json.Unmarshal(result, &received) != nil || received.Failed ||
		received.Prepared.Outcome != "forbidden" || received.Prepared.SendArguments != nil {
		return nil
	}
	target, access := strings.CutPrefix(received.Prepared.Reason, "access:")
	if !access || !providerName.MatchString(target) {
		return nil
	}
	key := "boxed-send:" + messageDigest(chat + "\x00" + target)[:40]
	return &gateway.MessagesAccessInput{Receiver: "app:" + target, IdempotencyKey: key}
}

func (h *openCodeChatHelper) admitsAdapter(key string) bool {
	return h.adapterKey != "" && !h.retiring.Load() && subtle.ConstantTimeCompare([]byte(h.adapterKey), []byte(key)) == 1
}

// open is the only operation that can reserve a helper launch. It returns
// a private adapter value to the host plugin, outside its model-tool results.
func (m *openCodeMessaging) open(ctx context.Context, id string) projectwire.MessagesReply {
	h, reply := m.chat(ctx, id, true)
	if h == nil {
		return reply
	}
	if err := m.checkOpen(ctx, h); err != nil {
		m.drop(h)
		return openCodeMessagesReply(projectwire.MessagesOutcomeRefused, "retained_chat")
	}
	raw, _ := json.Marshal(map[string]string{"adapter_key": h.adapterKey})
	return projectwire.MessagesReply{Outcome: projectwire.MessagesOutcomeAnswered, Result: string(raw)}
}

// chat holds the entry through launch and shutdown. An entry that is closing
// occupies its chat and its capacity until its job has fully ended.
func (m *openCodeMessaging) chat(ctx context.Context, id string, open bool) (*openCodeChatHelper, projectwire.MessagesReply) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_ended")
	}
	h := m.chats[id]
	if h == nil && open {
		if m.live >= openCodeChatHelpers || m.started >= openCodeChatStarts {
			m.mu.Unlock()
			return nil, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_capacity")
		}
		h = &openCodeChatHelper{id: id, ready: make(chan struct{})}
		m.chats[id] = h
		m.live++
		m.started++
		m.tasks.Add(1)
		go func() {
			defer m.tasks.Done()
			m.start(h)
		}()
	}
	if h == nil || h.retiring.Load() || !open && !h.isReady() {
		m.mu.Unlock()
		return nil, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_ended")
	}
	m.mu.Unlock()
	select {
	case <-h.ready:
	case <-ctx.Done():
		return nil, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "cancelled")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.reply != nil {
		m.retireLocked(h)
		return nil, *h.reply
	}
	if h.retiring.Load() || h.ended() {
		m.retireLocked(h)
		return nil, openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_ended")
	}
	return h, openCodeMessagesReply(projectwire.MessagesOutcomeAnswered, "")
}

// start resolves and holds the current kept image before launching the one
// permitted binary. Only the fixed vendor chat and a fresh private adapter key
// enter its environment.
func (m *openCodeMessaging) start(h *openCodeChatHelper) {
	defer close(h.ready)
	ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
	defer cancel()
	image, result := openCodeEnrollment(ctx, m.directory)
	if result.Outcome != projectwire.MessagesOutcomeAnswered {
		h.reply = &result
		return
	}
	h.image = image
	unlock, err := m.holdOpen(ctx, image, h.id)
	if err != nil {
		outcome := projectwire.MessagesOutcomeUnavailable
		if errors.Is(err, errPresenceCallerRefused) {
			outcome = projectwire.MessagesOutcomeRefused
		}
		reply := openCodeMessagesReply(outcome, "retained_chat")
		h.reply = &reply
		return
	}
	defer unlock()
	key, err := boxLaunchNonce()
	if err != nil {
		reply := openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_key")
		h.reply = &reply
		return
	}
	h.adapterKey = key
	held, err := openHeldApplicationImage(ctx, fileid.Self, image.Program)
	if err != nil {
		reply := openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "enrolled_image")
		h.reply = &reply
		return
	}
	defer held.Close()
	if applicationV3HeldKey(held) != image.Key || h.retiring.Load() {
		reply := openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "enrolled_image")
		h.reply = &reply
		return
	}
	options := supervision.Options{
		Executable: held.program, Dir: filepath.Dir(held.program), ForceTimeout: 5 * time.Second,
		Args: []string{"--" + nativecli.RuntimeOwnedOpenCodeFlag},
		Env: openCodeHelperEnvironment(os.Environ(), []string{
			"OA_OPENCODE_HOST_CHAT_ID=" + h.id,
			"OA_OPENCODE_ADAPTER_KEY=" + h.adapterKey,
		}),
	}
	current := func() error {
		if h.retiring.Load() || held.Recheck(ctx) != nil {
			return errPresenceCallerRefused
		}
		return m.directory.checkOpenCodeHelperEnrollment(ctx, image)
	}
	record := func(job *openCodeHelperJob) (func(), error) {
		if h.retiring.Load() || held.Recheck(ctx) != nil {
			return nil, errPresenceCallerRefused
		}
		return m.record(ctx, job, image, h)
	}
	if err := h.launch(ctx, options, m.output, record, current); err != nil {
		complain("OpenCode messaging helper launch:", err)
		reply := openCodeMessagesReply(projectwire.MessagesOutcomeUnavailable, "helper_launch")
		h.reply = &reply
	}
}

func (m *openCodeMessaging) drop(h *openCodeChatHelper) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retireLocked(h)
}

func (m *openCodeMessaging) end(chatID string) projectwire.MessagesReply {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.chats[chatID]; h != nil {
		m.retireLocked(h)
	}
	return openCodeMessagesReply(projectwire.MessagesOutcomeAnswered, "")
}

func (m *openCodeMessaging) retireAbsent(live map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for chat, h := range m.chats {
		if !live[chat] {
			m.retireLocked(h)
		}
	}
}

func (m *openCodeMessaging) retireLocked(h *openCodeChatHelper) {
	if !h.retiring.CompareAndSwap(false, true) {
		return
	}
	m.tasks.Add(1)
	go func() {
		defer m.tasks.Done()
		<-h.ready
		h.close()
		m.mu.Lock()
		delete(m.chats, h.id)
		m.live--
		m.mu.Unlock()
	}()
}

// Close joins this occurrence's launches and ends all of its helper jobs.
func (m *openCodeMessaging) Close() {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	for _, h := range m.chats {
		m.retireLocked(h)
	}
	m.mu.Unlock()
	m.tasks.Wait()
}

// errOpenCodeHelperEnded is a call on a helper whose process ended.
var errOpenCodeHelperEnded = errors.New("the chat's helper ended")

// openCodeRPCError is a JSON-RPC error a helper answered.
type openCodeRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *openCodeRPCError) Error() string {
	return fmt.Sprintf("helper error %d: %s", e.Code, e.Message)
}

type openCodeRPCAnswer struct {
	result json.RawMessage
	err    *openCodeRPCError
}

// openCodeChatHelper is one chat's helper: the MCP stdio client the plugin
// held for it, now held by the runtime.
type openCodeChatHelper struct {
	id, adapterKey string
	image          applicationAgentImage
	// ready closes once the start finished; reply is set when it failed.
	ready chan struct{}
	reply *projectwire.MessagesReply
	// Retiring invalidates the receipt before stopping the job.
	retiring atomic.Bool

	process   *supervision.Process
	stdin     *os.File
	closeOnce sync.Once
	writeMu   sync.Mutex
	mu        sync.Mutex
	pending   map[int64]chan openCodeRPCAnswer
	next      int64
	done      chan struct{}
	exited    chan struct{}
}

// launch records the exact suspended process before it can announce native
// presence. The runtime still controls the full job for cleanup.
func (h *openCodeChatHelper) launch(ctx context.Context, options supervision.Options, output *openCodeHelperOutput, record func(*openCodeHelperJob) (func(), error), beforeStart func() error) error {
	childIn, stdin, err := os.Pipe()
	if err != nil {
		return err
	}
	defer childIn.Close()
	stdout, childOut, err := os.Pipe()
	if err != nil {
		stdin.Close()
		return err
	}
	defer childOut.Close()
	keep := false
	defer func() {
		if !keep {
			stdin.Close()
			stdout.Close()
		}
	}()
	options.Stdin, options.Stdout = childIn, childOut
	var stderr *os.File
	if output != nil {
		read, write, err := os.Pipe()
		if err != nil {
			return err
		}
		stderr, options.Stderr = read, write
		defer write.Close()
		defer func() {
			if !keep {
				read.Close()
			}
		}()
	}
	var receipt *openCodeHelperJob
	var withdraw func()
	if record != nil {
		options.BeforeRun = func(job uintptr) error {
			var err error
			receipt, err = suspendedOpenCodeHelper(job)
			if err != nil {
				windows.CloseHandle(windows.Handle(job))
				return err
			}
			withdraw, err = record(receipt)
			return err
		}
	}
	if beforeStart != nil {
		if err := beforeStart(); err != nil {
			return err
		}
	}
	process, err := supervision.Start(ctx, options)
	if err != nil {
		if withdraw != nil {
			withdraw()
		}
		if receipt != nil {
			receipt.close()
		}
		return err
	}
	// The child owns its duplicated handles. Drop the parent copies before
	// waiting for MCP so an early exit closes every writer we are reading.
	childIn.Close()
	childOut.Close()
	if options.Stderr != nil {
		options.Stderr.Close()
	}
	keep = true
	h.process, h.stdin = process, stdin
	if stderr != nil {
		go func() {
			defer stderr.Close()
			output.read(stderr, options.Executable, process.PID(), "stderr")
		}()
	}
	h.pending = map[int64]chan openCodeRPCAnswer{}
	h.done, h.exited = make(chan struct{}), make(chan struct{})
	go func() {
		if _, err := process.Wait(); err != nil {
			complain("OpenCode messaging helper job:", err)
		}
		if withdraw != nil {
			withdraw()
		}
		if receipt != nil {
			receipt.close()
		}
		close(h.exited)
	}()
	go func() {
		defer stdout.Close()
		h.read(stdout)
	}()
	result, err := h.request(ctx, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "oa-opencode-native-plugin", "version": "1"}})
	if err == nil {
		var initialized struct {
			ProtocolVersion string          `json:"protocolVersion"`
			ServerInfo      json.RawMessage `json:"serverInfo"`
			Capabilities    json.RawMessage `json:"capabilities"`
		}
		if json.Unmarshal(result, &initialized) != nil || initialized.ProtocolVersion != "2025-11-25" || initialized.ServerInfo == nil || initialized.Capabilities == nil {
			err = errors.New("the helper did not initialize")
		}
	}
	if err == nil {
		err = h.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	}
	if err != nil {
		h.close()
		return err
	}
	return nil
}

func (h *openCodeChatHelper) isReady() bool {
	select {
	case <-h.ready:
		return true
	default:
		return false
	}
}

func (h *openCodeChatHelper) ended() bool {
	select {
	case <-h.ready:
	default:
		return false
	}
	if h.done == nil {
		return true
	}
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

func (h *openCodeChatHelper) send(frame any) error {
	line, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	if _, err := h.stdin.Write(append(line, '\n')); err != nil {
		return errOpenCodeHelperEnded
	}
	return nil
}

// request sends one request and waits for its answer, the helper's end or
// the caller's end, which cancels it at the helper.
func (h *openCodeChatHelper) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	answer := make(chan openCodeRPCAnswer, 1)
	h.mu.Lock()
	select {
	case <-h.done:
		h.mu.Unlock()
		return nil, errOpenCodeHelperEnded
	default:
	}
	h.next++
	id := h.next
	h.pending[id] = answer
	h.mu.Unlock()
	forget := func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}
	if err := h.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		forget()
		return nil, err
	}
	select {
	case got := <-answer:
		if got.err != nil {
			return nil, got.err
		}
		return got.result, nil
	case <-h.done:
		forget()
		return nil, errOpenCodeHelperEnded
	case <-ctx.Done():
		forget()
		//unchecked: a helper that cannot take the cancellation has ended
		h.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id, "reason": "Request cancelled"}})
		return nil, ctx.Err()
	}
}

// read routes the helper's answers to their requests until its output ends.
// A request from the helper is answered "method not found", as the plugin
// answered it.
func (h *openCodeChatHelper) read(stdout io.Reader) {
	defer close(h.done)
	reader := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := openCodeReadLine(reader, 8<<20)
		if err != nil {
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var frame struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Result json.RawMessage   `json:"result"`
			Error  *openCodeRPCError `json:"error"`
		}
		if json.Unmarshal(line, &frame) != nil {
			return
		}
		if frame.Method != "" {
			if frame.ID != nil {
				//unchecked: a helper that cannot take the answer has ended
				h.send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
			}
			continue
		}
		var id int64
		if json.Unmarshal(frame.ID, &id) != nil {
			continue
		}
		h.mu.Lock()
		answer := h.pending[id]
		delete(h.pending, id)
		h.mu.Unlock()
		if answer != nil {
			answer <- openCodeRPCAnswer{result: frame.Result, err: frame.Error}
		}
	}
}

// openCodeReadLine reads one line of at most limit bytes.
func openCodeReadLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, prefix, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, errors.New("a helper line exceeds its bound")
		}
		if !prefix {
			return line, nil
		}
	}
}

// close ends the helper: its input closes, and a helper still running after
// a second is stopped.
func (h *openCodeChatHelper) close() {
	if h.process == nil {
		return
	}
	h.closeOnce.Do(func() {
		// A stuck request may be writing; closing its input need not take
		// writeMu before the timeout can stop the whole helper job.
		timer := time.AfterFunc(time.Second, func() {
			if err := h.process.Stop(); err != nil {
				complain("OpenCode messaging helper stop:", err)
			}
		})
		defer timer.Stop()
		h.stdin.Close()
		<-h.exited
		<-h.done
	})
}
