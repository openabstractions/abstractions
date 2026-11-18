//go:build windows && !panel

package win

import (
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

// An authority-granting prompt counts an answer only when a person's own
// mouse or keyboard pressed the answer button (POPUP-STYLE Q14 part D, owner
// decision 2026-11-12). Person input is judged per click (ruling 49.2): the
// one hook event that produced the click decides by its own injected flags.
//
// While such a prompt shows, low-level mouse and keyboard hooks on a
// dedicated thread note each button release and each Enter, Space and
// Alt+access-key press with its time stamp and Windows' injected flags. The
// prompt decides a click while its UI thread handles the input message that
// caused it, and that message's GetMessageTime keys its hook event. Two
// Microsoft-documented guarantees make the key sound:
//   - LowLevelMouseProc and LowLevelKeyboardProc: "The system calls this
//     function every time a new mouse [keyboard] input event is about to be
//     posted into a thread input queue." The event is noted before its
//     message can be retrieved.
//   - KBDLLHOOKSTRUCT.time is "equivalent to what GetMessageTime would return
//     for this message"; MSLLHOOKSTRUCT.time is "the time stamp for this
//     message". GetMessageTime is the time of the last message the thread
//     retrieved.
// A click counts when the UI thread handles a message from its own queue
// (InSendMessage is false), a noted event at that message's time matches the
// button, and every such event is real. An answering message's events are
// spent. A click with no matching event (BM_CLICK, a WM_COMMAND or
// TDM_CLICK_BUTTON from another program, UI Automation Invoke) or with an
// injected one (SendInput, keybd_event) is ignored, logged, and the prompt
// stays open.
//
// This interim leaves three gaps for 0.9.0's privileged presenter: code
// injected into the presenter itself; the On-Screen Keyboard, whose keys
// Windows flags as injected; and a click another program posts to the very
// button a person released the mouse over, in the same clock tick, when that
// release clicked nothing.

var (
	inputSetHook       = user32.NewProc("SetWindowsHookExW")
	inputUnhook        = user32.NewProc("UnhookWindowsHookEx")
	inputNextHook      = user32.NewProc("CallNextHookEx")
	inputPeekMessage   = user32.NewProc("PeekMessageW")
	inputPostThread    = user32.NewProc("PostThreadMessageW")
	inputGetForeground = user32.NewProc("GetForegroundWindow")
	inputGetAncestor   = user32.NewProc("GetAncestor")
	inputFromPhysical  = user32.NewProc("WindowFromPhysicalPoint")
	inputMessageClock  = user32.NewProc("GetMessageTime")
	inputInSend        = user32.NewProc("InSendMessage")
	inputMouseCallback = syscall.NewCallback(inputMouseHook)
	inputKeyCallback   = syscall.NewCallback(inputKeyHook)
	activeRealInput    atomic.Pointer[realInputGuard]
)

const (
	whKeyboardLL       = 13
	whMouseLL          = 14
	wmLButtonUp        = 0x0202
	wmRButtonUp        = 0x0205
	wmKeyDown          = 0x0100
	wmKeyUp            = 0x0101
	wmSysKeyDown       = 0x0104
	wmSysKeyUp         = 0x0105
	wmQuit             = 0x0012
	llmhfInjected      = 0x00000001
	llmhfLowerILInject = 0x00000002
	llkhfInjected      = 0x00000010
	llkhfLowerILInject = 0x00000002
	llkhfAltDown       = 0x00000020
	vkReturn           = 0x0D
	vkSpace            = 0x20
	gaRoot             = 2
	// realInputHeld bounds the noted events under a flood of input. Dropping
	// an unanswered event stops every message at or before its time from
	// answering.
	realInputHeld     = 256
	realInputLogLimit = 32
	noRealInputSource = "a window message or UI Automation, with no mouse or key press"
)

// msllHookStruct is MSLLHOOKSTRUCT.
type msllHookStruct struct {
	X, Y      int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// kbdllHookStruct is KBDLLHOOKSTRUCT.
type kbdllHookStruct struct {
	VK, Scan  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// realInputEvent is one noted press: a mouse button release over a window, or
// an Enter, Space or Alt+letter/digit key transition. Other keys are never
// noted, so text typed into a prompt's field (a provider key) is not kept.
type realInputEvent struct {
	time     uint32 // the hook's time stamp: its message's GetMessageTime
	mouse    bool
	vk       uint32
	target   uintptr // mouse: the window under the release, hit-tested when it happened
	root     uintptr // mouse: target's top-level window; key: the foreground window
	injected bool
	lowerIL  bool
}

// source names where an ignored answer came from, for the log. It holds no
// key, position or text.
func (e realInputEvent) source() string {
	device := "keyboard"
	if e.mouse {
		device = "mouse"
	}
	if e.lowerIL {
		return "injected " + device + " input from a lower-integrity program"
	}
	return "injected " + device + " input"
}

// realInputGuard holds the noted input for the one authority-granting prompt
// the presenter's UI thread shows.
type realInputGuard struct {
	kind    string
	mu      sync.Mutex
	pending []realInputEvent
	// horizon is the newest time of an event dropped unanswered. A message
	// at or before it may have lost its event and answers nothing.
	horizon uint32
	dropped bool
	logged  int
}

// clockAfter reports whether message time a is later than b. Message times
// wrap after 49.7 days; their difference stays ordered.
func clockAfter(a, b uint32) bool { return int32(a-b) > 0 }

func (g *realInputGuard) drop(e realInputEvent) {
	if !g.dropped || clockAfter(e.time, g.horizon) {
		g.horizon, g.dropped = e.time, true
	}
}

func (g *realInputGuard) record(e realInputEvent) {
	g.mu.Lock()
	if len(g.pending) == realInputHeld {
		g.drop(g.pending[0])
		g.pending = append(g.pending[:0], g.pending[1:]...)
	}
	g.pending = append(g.pending, e)
	g.mu.Unlock()
}

// arm starts counting input: a press noted before the answers were armed
// (while the buttons were still disabled) never answers.
func (g *realInputGuard) arm() {
	g.mu.Lock()
	for _, e := range g.pending {
		g.drop(e)
	}
	g.pending = g.pending[:0]
	g.mu.Unlock()
}

// realInputTarget describes the answer button whose click is being decided.
type realInputTarget struct {
	dialog    uintptr // the prompt's top-level window
	button    uintptr // the answer button's window
	isDefault bool    // the button is the prompt's own default (Enter)
	focused   bool    // the button holds the focus now
	label     string  // the button's label, for its access key
}

// realInputTargetOn describes button of dialog as it stands on the dialog's
// own thread.
func realInputTargetOn(dialog, button uintptr, isDefault bool, label string) realInputTarget {
	focus, _, _ := permissionGetFocus.Call()
	return realInputTarget{dialog: dialog, button: button, isDefault: isDefault, focused: button != 0 && focus == button, label: label}
}

func (t realInputTarget) matches(e realInputEvent) bool {
	if e.root != t.dialog {
		return false
	}
	if e.mouse {
		return t.button != 0 && e.target == t.button
	}
	switch e.vk {
	case vkReturn:
		return t.isDefault || t.focused
	case vkSpace:
		return t.focused
	}
	key := accessKey(t.label)
	return key != 0 && uint32(key) == e.vk
}

// accessKey is the letter or digit after a single & in a button label, upper
// case, or 0.
func accessKey(label string) rune {
	runes := []rune(label)
	for i := 0; i+1 < len(runes); i++ {
		if runes[i] != '&' {
			continue
		}
		if runes[i+1] == '&' {
			i++
			continue
		}
		r := unicode.ToUpper(runes[i+1])
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return 0
	}
	return 0
}

// decide reports whether the click on t counts. The UI thread makes it while
// handling the message it retrieved at messageTime; sent reports
// InSendMessage, a message another thread sent, which is no input. The
// noted events at messageTime that could have clicked t decide: any injected
// one refuses, and a real one answers once. With none, the click came from a
// message or UI Automation.
func (g *realInputGuard) decide(t realInputTarget, messageTime uint32, sent bool) (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if sent || g.dropped && !clockAfter(messageTime, g.horizon) {
		return false, noRealInputSource
	}
	person := false
	for _, e := range g.pending {
		if e.time != messageTime || !t.matches(e) {
			continue
		}
		if e.injected {
			return false, e.source()
		}
		person = true
	}
	if !person {
		return false, noRealInputSource
	}
	kept := g.pending[:0]
	for _, e := range g.pending {
		if e.time != messageTime {
			kept = append(kept, e)
		}
	}
	g.pending = kept
	return true, ""
}

// ignored writes one log line per ignored answer, up to a limit per prompt.
// The person is not told: nothing they did was refused.
func (g *realInputGuard) ignored(source string) {
	g.mu.Lock()
	g.logged++
	n := g.logged
	g.mu.Unlock()
	switch {
	case n < realInputLogLimit:
		slog.Warn("ignored an answer to a {kind} prompt; it came from {source}", "component", "native question", "kind", g.kind, "source", source)
	case n == realInputLogLimit:
		slog.Warn("ignored an answer to a {kind} prompt; it came from {source}; further ignored answers to this prompt are not logged", "component", "native question", "kind", g.kind, "source", source)
	}
}

// realInputAnswer decides an answer click on a prompt. A prompt without
// RealInputOnly answers as before. A RealInputOnly prompt whose guard is not
// running answers nothing.
func realInputAnswer(prompt QuestionPrompt, t realInputTarget) bool {
	if !prompt.RealInputOnly {
		return true
	}
	g := activeRealInput.Load()
	if g == nil {
		slog.Warn("ignored an answer to a {kind} prompt; the real-input check is not running", "component", "native question", "kind", prompt.Kind)
		return false
	}
	ok, source := g.decide(t, inputMessageTime(), inputSentFromAnotherThread())
	if !ok {
		g.ignored(source)
	}
	return ok
}

// armRealInput starts counting real input for the prompt on screen.
func armRealInput() {
	if g := activeRealInput.Load(); g != nil {
		g.arm()
	}
}

// guardRealInput installs the hooks for one authority-granting prompt. stop
// removes them; it is called on the same UI thread after the prompt closes.
func guardRealInput(kind string) (stop func(), err error) {
	if kind == "" {
		kind = "permission"
	}
	g := &realInputGuard{kind: kind}
	unhook, err := startRealInputHooks()
	if err != nil {
		return nil, err
	}
	activeRealInput.Store(g)
	return func() {
		activeRealInput.CompareAndSwap(g, nil)
		unhook()
	}, nil
}

// startRealInputHooks runs both low-level hooks on a thread of their own
// whose loop only waits, so a busy prompt thread never delays the person's
// input. Windows calls a low-level hook before it queues the input to the
// target window, so a click is noted before its button sees it.
func startRealInputHooks() (func(), error) {
	type started struct {
		thread uint32
		err    error
	}
	ready := make(chan started, 1)
	done := make(chan struct{})
	go func() {
		// The goroutine exits locked: its thread ends with it and never
		// returns to the pool with a message queue.
		runtime.LockOSThread()
		defer close(done)
		var msg [8]uint64                                                   // MSG
		inputPeekMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0, 0) // creates this thread's message queue
		instance, _, _ := getModuleHandle.Call(0)
		mouse, _, mouseErr := inputSetHook.Call(whMouseLL, inputMouseCallback, instance, 0)
		if mouse == 0 {
			ready <- started{err: fmt.Errorf("install the mouse hook: %w", mouseErr)}
			return
		}
		defer inputUnhook.Call(mouse)
		key, _, keyErr := inputSetHook.Call(whKeyboardLL, inputKeyCallback, instance, 0)
		if key == 0 {
			ready <- started{err: fmt.Errorf("install the keyboard hook: %w", keyErr)}
			return
		}
		defer inputUnhook.Call(key)
		ready <- started{thread: windows.GetCurrentThreadId()}
		for {
			if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0); int32(r) <= 0 {
				return
			}
		}
	}()
	s := <-ready
	if s.err != nil {
		<-done
		return nil, s.err
	}
	return func() {
		inputPostThread.Call(uintptr(s.thread), wmQuit, 0, 0)
		<-done
	}, nil
}

// inputWindowAt is the window under a physical screen point. A POINT is
// passed by value: one register on 64-bit Windows, two arguments on x86.
var inputWindowAt = func(x, y int32) uintptr {
	var h uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		h, _, _ = inputFromPhysical.Call(uintptr(uint32(x)) | uintptr(uint64(uint32(y))<<32))
	} else {
		h, _, _ = inputFromPhysical.Call(uintptr(uint32(x)), uintptr(uint32(y)))
	}
	return h
}

// inputMessageTime is GetMessageTime on the prompt's UI thread: the time of
// the message it is handling. A test replaces it, since a message a test
// posts carries the moment it was posted.
var inputMessageTime = func() uint32 {
	t, _, _ := inputMessageClock.Call()
	return uint32(t)
}

func inputSentFromAnotherThread() bool {
	r, _, _ := inputInSend.Call()
	return r != 0
}

// inputForeground is the foreground window when a key was pressed. A test
// replaces it: a private desktop never has the foreground.
var inputForeground = func() uintptr {
	h, _, _ := inputGetForeground.Call()
	return h
}

func inputRoot(h uintptr) uintptr {
	if h == 0 {
		return 0
	}
	root, _, _ := inputGetAncestor.Call(h, gaRoot)
	return root
}

func inputMouseHook(code int, wparam, lparam uintptr) uintptr {
	// Both releases are noted: with swapped buttons a left-handed person's
	// primary click may arrive as the right one.
	if code == 0 && (wparam == wmLButtonUp || wparam == wmRButtonUp) && lparam != 0 {
		if g := activeRealInput.Load(); g != nil {
			info := (*msllHookStruct)(nativePointer(lparam))
			target := inputWindowAt(info.X, info.Y)
			g.record(realInputEvent{time: info.Time, mouse: true, target: target, root: inputRoot(target),
				injected: info.Flags&(llmhfInjected|llmhfLowerILInject) != 0, lowerIL: info.Flags&llmhfLowerILInject != 0})
		}
	}
	return inputCallNext(code, wparam, lparam)
}

func inputKeyHook(code int, wparam, lparam uintptr) uintptr {
	if code == 0 && lparam != 0 && (wparam == wmKeyDown || wparam == wmKeyUp || wparam == wmSysKeyDown || wparam == wmSysKeyUp) {
		if g := activeRealInput.Load(); g != nil {
			info := (*kbdllHookStruct)(nativePointer(lparam))
			if noted := info.VK == vkReturn || info.VK == vkSpace ||
				info.Flags&llkhfAltDown != 0 && (info.VK >= '0' && info.VK <= '9' || info.VK >= 'A' && info.VK <= 'Z'); noted {
				g.record(realInputEvent{time: info.Time, vk: info.VK, root: inputRoot(inputForeground()),
					injected: info.Flags&(llkhfInjected|llkhfLowerILInject) != 0, lowerIL: info.Flags&llkhfLowerILInject != 0})
			}
		}
	}
	return inputCallNext(code, wparam, lparam)
}

// inputCallNext passes the event on unchanged: the hooks only observe.
func inputCallNext(code int, wparam, lparam uintptr) uintptr {
	r, _, _ := inputNextHook.Call(0, uintptr(code), wparam, lparam)
	return r
}
