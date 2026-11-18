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
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	messageswire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"golang.org/x/sys/windows"
)

// The runtime serves one fixed messaging helper per open vendor chat.
// boxChatHelperLimit bounds the helpers one launch keeps, one per chat: the
// bound the plugin kept for its own helpers.
const boxChatHelperLimit = 32

// boxChatCallBound is how long the broker keeps an ended call's receipt.
const boxChatCallBound = 2 * time.Minute

// boxChatCallFrame bounds one request frame on the session endpoint: the
// largest MessagesCall, about 262 KiB of arguments, with its envelope.
const boxChatCallFrame = 320 << 10

// boxChatStarts bounds the chats one launch starts a helper for.
const boxChatStarts = 256

// boxChatResultBound is the largest helper result a reply carries
// (MessagesReply.result).
const boxChatResultBound = 983040

// boxChatHelperEnvironmentNames are the person's variables a helper starts
// with, the set the plugin gave the helpers it started.
var boxChatHelperEnvironmentNames = []string{"APPDATA", "COMSPEC", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PATHEXT",
	"PROGRAMDATA", "SYSTEMROOT", "TEMP", "TMP", "USERDOMAIN", "USERNAME", "USERPROFILE", "WINDIR"}

// boxChatHelperFixture is a test seam: variables a test adds to every
// helper so a fixture helper reaches its isolated runtime.
var boxChatHelperFixture []string

// boxChatHelpers owns the helpers for one verified box occurrence.
type boxChatHelpers struct {
	ctx           context.Context
	cancel        context.CancelFunc
	directory     *applicationDirectory
	app           boxChatsApp
	output        *boxChatHelperOutput
	record        func(context.Context, *boxChatHelperJob, applicationAgentImage, *boxChatHelper) (func(), error)
	holdOpen      func(context.Context, applicationAgentImage, string) (func(), error)
	checkOpen     func(context.Context, *boxChatHelper) error
	mu            sync.Mutex
	chats         map[string]*boxChatHelper
	live, started int
	closed        bool
	tasks         sync.WaitGroup
}

func newBoxChatHelpers(parent context.Context, d *applicationDirectory, output *boxChatHelperOutput, record func(context.Context, *boxChatHelperJob, applicationAgentImage, *boxChatHelper) (func(), error)) *boxChatHelpers {
	ctx, cancel := context.WithCancel(parent)
	return &boxChatHelpers{ctx: ctx, cancel: cancel, directory: d, output: output,
		record: record, chats: map[string]*boxChatHelper{}}
}

func boxChatReplyOf(outcome messageswire.BoxChatOutcome, message string) messageswire.BoxChatReply {
	return messageswire.BoxChatReply{Outcome: outcome, Result: "{}", Message: message}
}

// boxChatEnrollment reads the runtime's own verified kept image. The box
// supplies no input to the lookup and Connect never presents or starts.
func boxChatEnrollment(ctx context.Context, d *applicationDirectory, app boxChatsApp) (applicationAgentImage, messageswire.BoxChatReply) {
	var image applicationAgentImage
	enrolled := d.currentAgentEnrollmentVerified(ctx, app.helper, &image)
	switch {
	case enrolled.Outcome == applications.OutcomeUnknown:
		return applicationAgentImage{}, boxChatReplyOf(messageswire.BoxChatOutcomeNotConnected, "")
	case enrolled.Outcome != applications.OutcomePage || enrolled.Enrollment == nil:
		return applicationAgentImage{}, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "enrollment")
	case enrolled.Enrollment.State == applications.AgentEnrollmentStatePending:
		return applicationAgentImage{}, boxChatReplyOf(messageswire.BoxChatOutcomeConnectPending, "")
	case enrolled.Enrollment.State != applications.AgentEnrollmentStateEnrolled:
		return applicationAgentImage{}, boxChatReplyOf(messageswire.BoxChatOutcomeNotConnected, "")
	case image.Key == "" || !filepath.IsAbs(image.Program) || identity.LocalPath(image.Program) != nil ||
		app.helperName != nil && !app.helperName(filepath.Base(image.Program)):
		return applicationAgentImage{}, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "enrolled_image")
	default:
		return image, boxChatReplyOf(messageswire.BoxChatOutcomeAnswered, "")
	}
}

// checkBoxChatHelperEnrollment refreshes the person's enrollment and exact
// registration binding. The image verifier reuses only a current file stamp.
//
// A committed change during the read (any Asks Book change or rights edit
// bumps the admission generation) leaves the read unproven, and the check
// reads again. Only a completed read that refuses, or the caller's
// deadline, refuses.
func (d *applicationDirectory) checkBoxChatHelperEnrollment(ctx context.Context, helper string, image applicationAgentImage) error {
	for attempt := 0; attempt < boxedEnrollmentReads; attempt++ {
		generation := d.agentAdmissionGeneration()
		var current applicationAgentImage
		read := d.currentAgentEnrollmentImage(ctx, helper, &current)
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

// boxChatHelperEnvironment starts with values fixed by the runtime and
// adds the person's named variables. The Windows supervisor passes the
// environment block directly, so each name has one value. Fixture values
// stand in for inherited values and cannot override fixed ones.
func boxChatHelperEnvironment(base, extra []string) []string {
	var env []string
	added := make(map[string]bool)
	add := func(name, entry string) {
		key := strings.ToUpper(name)
		if !added[key] {
			added[key] = true
			env = append(env, entry)
		}
	}
	for _, fixed := range [][]string{extra, boxChatHelperFixture} {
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
		for _, wanted := range boxChatHelperEnvironmentNames {
			if strings.EqualFold(name, wanted) {
				add(name, entry)
				break
			}
		}
	}
	return env
}

// call runs one messaging tool for a chat on its helper.
func (m *boxChatHelpers) call(ctx context.Context, in messageswire.BoxChatCall) messageswire.BoxChatReply {
	if !m.app.tools[in.Tool] {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden,
			"This box can call the allowed messaging tools.")
	}
	var arguments map[string]json.RawMessage
	if err := json.Unmarshal([]byte(in.Arguments), &arguments); err != nil || arguments == nil {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "A tool's arguments are one JSON object.")
	}
	helper, reply := m.chat(ctx, in.ChatID, false)
	if helper == nil {
		return reply
	}
	if !helper.admitsAdapter(in.Helper) {
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "helper_occurrence")
	}
	if err := m.checkOpen(ctx, helper); err != nil {
		m.drop(helper)
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "retained_chat")
	}
	result, err := helper.request(ctx, "tools/call", map[string]any{"name": in.Tool, "arguments": json.RawMessage(in.Arguments)})
	var failed *boxChatRPCError
	switch {
	case errors.As(err, &failed):
		return boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, fmt.Sprintf("rpc_error %d", failed.Code))
	case errors.Is(err, errBoxChatHelperEnded):
		m.drop(helper)
		return boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_ended")
	case err != nil:
		return boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "cancelled")
	case len(result) < 2 || len(result) > boxChatResultBound:
		return boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "result_too_large")
	}
	if in.Tool == "oa_messages_send" {
		if access := boxChatSendAccess(result, helper.id); access != nil {
			// The same helper's ordinary tool gate applies S5 to this ask.
			// The person answers through Asks. Send is never replayed here.
			_, _ = helper.request(ctx, "tools/call", map[string]any{"name": "oa_messages_request_access", "arguments": access})
		}
	}
	return messageswire.BoxChatReply{Outcome: messageswire.BoxChatOutcomeAnswered, Result: string(result)}
}

// First contact comes from a structured permission refusal on this exact
// helper's Send. Text, other refusals, and an already issued Send buy no ask.
func boxChatSendAccess(result json.RawMessage, chat string) *gateway.MessagesAccessInput {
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

func (h *boxChatHelper) admitsAdapter(key string) bool {
	return h.adapterKey != "" && !h.retiring.Load() && subtle.ConstantTimeCompare([]byte(h.adapterKey), []byte(key)) == 1
}

// open is the only operation that can reserve a helper launch. It returns
// a private adapter value to the host plugin, outside its model-tool results.
func (m *boxChatHelpers) open(ctx context.Context, id string) messageswire.BoxChatReply {
	h, reply := m.chat(ctx, id, true)
	if h == nil {
		return reply
	}
	if err := m.checkOpen(ctx, h); err != nil {
		m.drop(h)
		return boxChatReplyOf(messageswire.BoxChatOutcomeForbidden, "retained_chat")
	}
	return messageswire.BoxChatReply{Outcome: messageswire.BoxChatOutcomeAnswered, Result: "{}", Helper: h.adapterKey}
}

// chat holds the entry through launch and shutdown. An entry that is closing
// occupies its chat and its capacity until its job has fully ended.
func (m *boxChatHelpers) chat(ctx context.Context, id string, open bool) (*boxChatHelper, messageswire.BoxChatReply) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_ended")
	}
	h := m.chats[id]
	if h == nil && open {
		if m.live >= boxChatHelperLimit || m.started >= boxChatStarts {
			m.mu.Unlock()
			return nil, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_capacity")
		}
		h = &boxChatHelper{id: id, ready: make(chan struct{})}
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
		return nil, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_ended")
	}
	m.mu.Unlock()
	select {
	case <-h.ready:
	case <-ctx.Done():
		return nil, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "cancelled")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.reply != nil {
		m.retireLocked(h)
		return nil, *h.reply
	}
	if h.retiring.Load() || h.ended() {
		m.retireLocked(h)
		return nil, boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_ended")
	}
	return h, boxChatReplyOf(messageswire.BoxChatOutcomeAnswered, "")
}

// start resolves and holds the current kept image before launching the one
// permitted binary. Only the fixed vendor chat and a fresh private adapter key
// enter its environment.
func (m *boxChatHelpers) start(h *boxChatHelper) {
	defer close(h.ready)
	ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
	defer cancel()
	image, result := boxChatEnrollment(ctx, m.directory, m.app)
	if result.Outcome != messageswire.BoxChatOutcomeAnswered {
		h.reply = &result
		return
	}
	h.image = image
	unlock, err := m.holdOpen(ctx, image, h.id)
	if err != nil {
		outcome := messageswire.BoxChatOutcomeUnavailable
		if errors.Is(err, errPresenceCallerRefused) {
			outcome = messageswire.BoxChatOutcomeForbidden
		}
		reply := boxChatReplyOf(outcome, "retained_chat")
		h.reply = &reply
		return
	}
	defer unlock()
	key, err := boxLaunchNonce()
	if err != nil {
		reply := boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_name")
		h.reply = &reply
		return
	}
	h.adapterKey = key
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, image.Program)
	if err != nil {
		reply := boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "enrolled_image")
		h.reply = &reply
		return
	}
	defer held.Close()
	if applicationV3HeldKey(held) != image.Key || h.retiring.Load() {
		reply := boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "enrolled_image")
		h.reply = &reply
		return
	}
	options := supervision.Options{
		Executable: held.Program, Dir: filepath.Dir(held.Program), ForceTimeout: 5 * time.Second,
		Args: m.app.args,
		Env: boxChatHelperEnvironment(os.Environ(), []string{
			m.app.chatEnv + "=" + h.id,
			m.app.helperEnv + "=" + h.adapterKey,
		}),
	}
	current := func() error {
		if h.retiring.Load() || held.Recheck(ctx) != nil {
			return errPresenceCallerRefused
		}
		return m.directory.checkBoxChatHelperEnrollment(ctx, m.app.helper, image)
	}
	record := func(job *boxChatHelperJob) (func(), error) {
		if h.retiring.Load() || held.Recheck(ctx) != nil {
			return nil, errPresenceCallerRefused
		}
		return m.record(ctx, job, image, h)
	}
	h.client = m.app.client
	if err := h.launch(ctx, options, m.output, record, current); err != nil {
		complain("box chat helper launch ("+m.app.helper+"):", err)
		reply := boxChatReplyOf(messageswire.BoxChatOutcomeUnavailable, "helper_launch")
		h.reply = &reply
	}
}

func (m *boxChatHelpers) drop(h *boxChatHelper) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retireLocked(h)
}

func (m *boxChatHelpers) end(chatID string) messageswire.BoxChatReply {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.chats[chatID]; h != nil {
		m.retireLocked(h)
	}
	return boxChatReplyOf(messageswire.BoxChatOutcomeAnswered, "")
}

func (m *boxChatHelpers) retireAbsent(live map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for chat, h := range m.chats {
		if !live[chat] {
			m.retireLocked(h)
		}
	}
}

func (m *boxChatHelpers) retireLocked(h *boxChatHelper) {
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
func (m *boxChatHelpers) Close() {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	for _, h := range m.chats {
		m.retireLocked(h)
	}
	m.mu.Unlock()
	m.tasks.Wait()
}

// errBoxChatHelperEnded is a call on a helper whose process ended.
var errBoxChatHelperEnded = errors.New("the chat's helper ended")

// boxChatRPCError is a JSON-RPC error a helper answered.
type boxChatRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *boxChatRPCError) Error() string {
	return fmt.Sprintf("helper error %d: %s", e.Code, e.Message)
}

type boxChatRPCAnswer struct {
	result json.RawMessage
	err    *boxChatRPCError
}

// boxChatHelper is one chat's helper: the MCP stdio client the plugin
// held for it, now held by the runtime.
type boxChatHelper struct {
	// client is the MCP client name the helper is given.
	client         string
	id, adapterKey string
	image          applicationAgentImage
	// ready closes once the start finished; reply is set when it failed.
	ready chan struct{}
	reply *messageswire.BoxChatReply
	// Retiring invalidates the receipt before stopping the job.
	retiring atomic.Bool

	process   *supervision.Process
	stdin     *os.File
	closeOnce sync.Once
	writeMu   sync.Mutex
	mu        sync.Mutex
	pending   map[int64]chan boxChatRPCAnswer
	next      int64
	done      chan struct{}
	exited    chan struct{}
}

// launch records the exact suspended process before it can announce native
// presence. The runtime still controls the full job for cleanup.
func (h *boxChatHelper) launch(ctx context.Context, options supervision.Options, output *boxChatHelperOutput, record func(*boxChatHelperJob) (func(), error), beforeStart func() error) error {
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
	var receipt *boxChatHelperJob
	var withdraw func()
	if record != nil {
		options.BeforeRun = func(job uintptr) error {
			var err error
			receipt, err = suspendedBoxChatHelper(job)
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
	h.pending = map[int64]chan boxChatRPCAnswer{}
	h.done, h.exited = make(chan struct{}), make(chan struct{})
	go func() {
		if _, err := process.Wait(); err != nil {
			complain("box chat helper job:", err)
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
		"clientInfo": map[string]string{"name": h.client, "version": "1"}})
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

func (h *boxChatHelper) isReady() bool {
	select {
	case <-h.ready:
		return true
	default:
		return false
	}
}

func (h *boxChatHelper) ended() bool {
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

func (h *boxChatHelper) send(frame any) error {
	line, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	if _, err := h.stdin.Write(append(line, '\n')); err != nil {
		return errBoxChatHelperEnded
	}
	return nil
}

// request sends one request and waits for its answer, the helper's end or
// the caller's end, which cancels it at the helper.
func (h *boxChatHelper) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	answer := make(chan boxChatRPCAnswer, 1)
	h.mu.Lock()
	select {
	case <-h.done:
		h.mu.Unlock()
		return nil, errBoxChatHelperEnded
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
		return nil, errBoxChatHelperEnded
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
func (h *boxChatHelper) read(stdout io.Reader) {
	defer close(h.done)
	reader := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := boxChatReadLine(reader, 8<<20)
		if err != nil {
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var frame struct {
			ID     json.RawMessage  `json:"id"`
			Method string           `json:"method"`
			Result json.RawMessage  `json:"result"`
			Error  *boxChatRPCError `json:"error"`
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
			answer <- boxChatRPCAnswer{result: frame.Result, err: frame.Error}
		}
	}
}

// boxChatReadLine reads one line of at most limit bytes.
func boxChatReadLine(reader *bufio.Reader, limit int) ([]byte, error) {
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
func (h *boxChatHelper) close() {
	if h.process == nil {
		return
	}
	h.closeOnce.Do(func() {
		// A stuck request may be writing; closing its input need not take
		// writeMu before the timeout can stop the whole helper job.
		timer := time.AfterFunc(time.Second, func() {
			if err := h.process.Stop(); err != nil {
				complain("box chat helper stop:", err)
			}
		})
		defer timer.Stop()
		h.stdin.Close()
		<-h.exited
		<-h.done
	})
}
