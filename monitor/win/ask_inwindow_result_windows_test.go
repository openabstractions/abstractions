//go:build windows && !panel

package win

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// The in-window result's timing (ASK-INWINDOW-RESULT): the sentence shows
// once it arrives within the wait bound, stays for the hold and the window
// closes; no sentence by the bound closes it with nothing shown.
func TestInWindowResultStepsShowHoldAndBound(t *testing.T) {
	start := time.Unix(1000, 0)
	results := make(chan string, 1)
	r := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return results }, ResultWait: 2 * time.Second, ResultHold: time.Second}, firstQuestionButton, "allow", start)
	if step, _ := r.step(start.Add(time.Second)); step != inWindowWait || r.closable() {
		t.Fatal("a committing window must wait and refuse a close")
	}
	results <- "Claude can send messages to OpenCode."
	if step, sentence := r.step(start.Add(1500 * time.Millisecond)); step != inWindowShow || sentence != "Claude can send messages to OpenCode." || !r.closable() {
		t.Fatalf("step=%d sentence=%q", step, sentence)
	}
	if step, _ := r.step(start.Add(2400 * time.Millisecond)); step != inWindowWait {
		t.Fatal("the sentence must stay for its hold, past the wait bound")
	}
	if step, _ := r.step(start.Add(2500 * time.Millisecond)); step != inWindowClose {
		t.Fatal("the window must close after the hold")
	}

	hung := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return make(chan string) }, ResultWait: 2 * time.Second}, firstQuestionButton, "allow", start)
	if step, _ := hung.step(start.Add(1999 * time.Millisecond)); step != inWindowWait {
		t.Fatal("closed before the bound")
	}
	if step, sentence := hung.step(start.Add(2 * time.Second)); step != inWindowClose || sentence != "" || hung.closable() {
		t.Fatal("a hung commit must close at the bound with no sentence")
	}

	late := make(chan string, 1)
	timedOut := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return late }, ResultWait: time.Second}, firstQuestionButton, "allow", start)
	timedOut.step(start.Add(time.Second))
	late <- "too late"
	if timedOut.closable() {
		t.Fatal("a sentence after the bound must never show")
	}

	empty := make(chan string, 1)
	empty <- ""
	if step, _ := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return empty }}, firstQuestionButton, "allow", start).step(start); step != inWindowClose {
		t.Fatal("an empty sentence closes at once")
	}
	if step, _ := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return nil }}, firstQuestionButton, "allow", start).step(start); step != inWindowClose {
		t.Fatal("a commit that was already begun closes at once")
	}
	if d := beginInWindowResult(QuestionPrompt{Commit: func(string) <-chan string { return nil }}, firstQuestionButton, "allow", start); d.wait != inWindowDefaultWait || d.hold != inWindowDefaultHold {
		t.Fatal("unbounded prompt")
	}
	form := QuestionPrompt{Commit: func(string) <-chan string { return nil }, CredentialForm: &CredentialForm{},
		Choices: []QuestionChoice{{"Allow", "allow"}, {"Not now", "refuse"}}}
	if questionCommits(form, 0) || !questionCommits(form, 1) || questionCommits(QuestionPrompt{Choices: form.Choices}, 1) || questionCommits(form, 2) {
		t.Fatal("a credential Allow keeps its own flow, and only offered answers commit")
	}
}

func inWindowFixture(commit func(string) <-chan string, wait, hold time.Duration) QuestionPrompt {
	empty := ""
	return QuestionPrompt{
		Title: "OA in-window result fixture", Permission: true, Level: PromptLevelGray,
		Instruction: "Allow Claude to send messages to OpenCode?",
		Content:     "Claude\nPublisher: Anthropic (verified)\n\nIt can act on them while you're away.",
		Choices:     []QuestionChoice{{"Allow", "allow"}, {"Don't allow", "refuse"}}, Default: "refuse", Dismiss: "refuse",
		Details: "OpenCode receives the tasks in its own chat. You can remove this permission in Permissions.",
		PermissionView: &PermissionView{Question: "Allow Claude to send messages to OpenCode?", Requester: "Claude",
			Publisher: "Publisher: Anthropic (verified)", Scope: "It can act on them while you're away.", Warning: &empty},
		Commit: commit, ResultWait: wait, ResultHold: hold,
	}
}

// resultDialog is a fixture question on the private render desktop.
type resultDialog struct {
	hwnd   uintptr
	answer chan string
	task   bool
}

func openResultDialog(t *testing.T, desktop uintptr, prompt QuestionPrompt, task bool) resultDialog {
	t.Helper()
	activePermissionDialog.Store(0)
	activeTaskDialogHwnd.Store(0)
	questionArmed.Store(false)
	d := resultDialog{answer: make(chan string, 1), task: task}
	onRenderDesktop(t, desktop, func() {
		defer withPanelManifest(t)()
		if permissionThreadDPI.Find() == nil {
			permissionThreadDPI.Call(^uintptr(3))
		}
		var option string
		var err error
		if task {
			prompt.chime = newQuestionChime(prompt)
			option, err = showTaskDialogQuestion(prompt)
		} else {
			option, err = ShowQuestion(Occurrence{ID: "fixture-inwindow-result", Prompt: prompt})
		}
		if err != nil {
			option = "error: " + err.Error()
		}
		d.answer <- option
	})
	active := &activePermissionDialog
	if task {
		active = &activeTaskDialogHwnd
	}
	for deadline := time.Now().Add(5 * time.Second); d.hwnd == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		d.hwnd = active.Load()
	}
	if d.hwnd == 0 {
		select {
		case option := <-d.answer:
			t.Fatalf("the fixture did not appear: %s", option)
		default:
		}
		t.Fatal("the fixture did not appear")
	}
	if task {
		// The TaskDialog arms on its own timer, which Windows throttles for a
		// window nobody can see.
		for deadline := time.Now().Add(10 * time.Second); !questionArmed.Load() && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		}
		if !questionArmed.Load() {
			t.Fatal("the TaskDialog's answers did not arm")
		}
	} else {
		time.Sleep(600 * time.Millisecond)
		button, _, _ := permissionGetItem.Call(d.hwnd, firstQuestionButton)
		armed(t, d.hwnd, button)
	}
	return d
}

// buttons are the answer buttons' windows, by label for the TaskDialog.
func (d resultDialog) buttons(prompt QuestionPrompt) []uintptr {
	var out []uintptr
	for i, choice := range prompt.Choices {
		if d.task {
			out = append(out, findTaskDialogButton(d.hwnd, choice.Label))
		} else {
			h, _, _ := permissionGetItem.Call(d.hwnd, uintptr(firstQuestionButton+i))
			out = append(out, h)
		}
	}
	return out
}

func (d resultDialog) click(index int) {
	if d.task {
		sendMessage.Call(d.hwnd, tdmClickButton, uintptr(firstQuestionButton+index), 0)
		return
	}
	sendMessage.Call(d.hwnd, wmCommand, uintptr(firstQuestionButton+index), 0)
}

func (d resultDialog) close() {
	if d.task {
		sendMessage.Call(d.hwnd, tdmClickButton, idcCancel, 0)
		return
	}
	sendMessage.Call(d.hwnd, permissionWMClose, 0, 0)
}

// tick delivers the result timer, which Windows throttles for a window
// nobody can see. The TaskDialog's own timer cannot be delivered; its test
// waits for it.
func (d resultDialog) tick() {
	if !d.task {
		sendMessage.Call(d.hwnd, permissionWMTimer, permissionResultTimerID, 0)
	}
}

// waitClosed ticks the window until it closes and returns its option and
// how long it took.
func (d resultDialog) waitClosed(t *testing.T, limit time.Duration) (string, time.Duration) {
	t.Helper()
	start := time.Now()
	for deadline := start.Add(limit); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		select {
		case option := <-d.answer:
			return option, time.Since(start)
		default:
		}
		d.tick()
	}
	t.Fatal("the window did not close")
	return "", 0
}

func allDisabled(t *testing.T, buttons []uintptr) {
	t.Helper()
	for i, h := range buttons {
		if h == 0 {
			t.Fatalf("button %d not found", i)
		}
		if enabled, _, _ := permissionIsEnabled.Call(h); enabled != 0 {
			t.Fatalf("button %d is enabled after the answer", i)
		}
	}
}

func headingTexts(hwnd uintptr) []string {
	var texts []string
	for _, c := range measureRender(hwnd).Controls {
		if c.Class == "Static" && c.Visible {
			texts = append(texts, c.Text)
		}
	}
	return texts
}

// noSecondDialog checks that no question window opens after the close.
func noSecondDialog(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(400 * time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if activePermissionDialog.Load() != 0 || activeTaskDialogHwnd.Load() != 0 {
			t.Fatal("a second dialog opened after the result window closed")
		}
	}
}

func saveResultCapture(t *testing.T, name string, img image.Image) {
	t.Helper()
	dir := os.Getenv("OA_ASK_RESULT_CAPTURE")
	if dir == "" || img == nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	t.Logf("saved %s", path)
}

// headerChanged reports whether the TaskDialog's main-instruction band, the
// rows below the title bar, differs between two captures. A TaskDialog draws
// its text without child windows, so a capture is the way to read it.
func headerChanged(before, after image.Image) bool {
	if before.Bounds() != after.Bounds() {
		return true
	}
	b := before.Bounds()
	differing := 0
	for y := b.Min.Y + b.Dy()*12/100; y < b.Min.Y+b.Dy()*35/100; y++ {
		for x := b.Min.X + b.Dx()/10; x < b.Max.X; x++ {
			if before.At(x, y) != after.At(x, y) {
				differing++
			}
		}
	}
	return differing > 50
}

func captureResult(t *testing.T, desktop, hwnd uintptr) image.Image {
	if os.Getenv("OA_ASK_RESULT_CAPTURE") == "" {
		return nil
	}
	return captureAlways(t, desktop, hwnd)
}

func captureAlways(t *testing.T, desktop, hwnd uintptr) image.Image {
	var img image.Image
	<-onRenderDesktop(t, desktop, func() {
		if permissionThreadDPI.Find() == nil {
			permissionThreadDPI.Call(^uintptr(3))
		}
		time.Sleep(300 * time.Millisecond) // painted
		img = printRender(t, hwnd)
	})
	return img
}

// The Windows 11 dialog keeps the window open after the click with every
// button disabled, shows the result sentence in the question line's place
// and closes after the hold with the person's choice. A close while the
// answer commits is ignored. OA_ASK_RESULT_CAPTURE=<folder> saves the
// question before the click and the result after it.
func TestAskWindowShowsResultInSameWindow(t *testing.T) {
	if !modernPermissionFor(QuestionPrompt{Permission: true}, windowsVersion()) {
		t.Skip("needs the Windows 11 renderer")
	}
	countPermissionChimes(t)
	desktop := newRenderDesktop(t)
	results := make(chan string, 1)
	var committed atomic.Value
	prompt := inWindowFixture(func(option string) <-chan string { committed.Store(option); return results }, 5*time.Second, 700*time.Millisecond)
	d := openResultDialog(t, desktop, prompt, false)
	saveResultCapture(t, "windows11-before", captureResult(t, desktop, d.hwnd))
	d.click(0)
	if committed.Load() != "allow" {
		t.Fatalf("committed %v", committed.Load())
	}
	time.Sleep(200 * time.Millisecond)
	d.close() // ignored while the answer commits
	d.tick()
	select {
	case option := <-d.answer:
		t.Fatalf("the window closed while the answer committed: %q", option)
	default:
	}
	allDisabled(t, d.buttons(prompt))
	if texts := headingTexts(d.hwnd); !slices.Contains(texts, prompt.PermissionView.Question) {
		t.Fatalf("the question line changed before the result: %q", texts)
	}
	const sentence = "Claude can send messages to OpenCode."
	results <- sentence
	d.tick()
	if texts := headingTexts(d.hwnd); !slices.Contains(texts, sentence) || slices.Contains(texts, prompt.PermissionView.Question) {
		t.Fatalf("the result did not replace the question line: %q", texts)
	}
	allDisabled(t, d.buttons(prompt))
	saveResultCapture(t, "windows11-after", captureResult(t, desktop, d.hwnd))
	option, took := d.waitClosed(t, 5*time.Second)
	if option != "allow" || took < 400*time.Millisecond {
		t.Fatalf("option=%q after %v", option, took)
	}
	noSecondDialog(t)
}

// Ticket tests 1 and 3 on Windows 11: a hung commit closes the window at
// the bound with its buttons disabled and the question line unchanged, and
// no second dialog opens.
func TestAskWindowHungCommitClosesAtTheBound(t *testing.T) {
	if !modernPermissionFor(QuestionPrompt{Permission: true}, windowsVersion()) {
		t.Skip("needs the Windows 11 renderer")
	}
	countPermissionChimes(t)
	desktop := newRenderDesktop(t)
	const bound = 900 * time.Millisecond
	prompt := inWindowFixture(func(string) <-chan string { return make(chan string) }, bound, time.Second)
	d := openResultDialog(t, desktop, prompt, false)
	clicked := time.Now()
	d.click(0)
	d.close()
	allDisabled(t, d.buttons(prompt))
	var option string
	for deadline := time.Now().Add(5 * time.Second); option == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		select {
		case option = <-d.answer:
			continue
		default:
		}
		if texts := headingTexts(d.hwnd); !slices.Contains(texts, prompt.PermissionView.Question) {
			t.Fatalf("a hung commit changed the question line: %q", texts)
		}
		allDisabled(t, d.buttons(prompt))
		d.tick()
	}
	if took := time.Since(clicked); option != "allow" || took < bound || took > bound+2*time.Second {
		t.Fatalf("option=%q closed after %v, bound %v", option, took, bound)
	}
	noSecondDialog(t)
}

// The TaskDialog fallback keeps the same lifecycle: disabled buttons while
// the answer commits, the result in the main instruction, then the close;
// and a hung commit closes at the bound.
func TestAskWindowTaskDialogResultAndBound(t *testing.T) {
	countPermissionChimes(t)
	desktop := newRenderDesktop(t)
	var missing error
	<-onRenderDesktop(t, desktop, func() { defer withPanelManifest(t)(); missing = taskDialogIndirect.Find() })
	if missing != nil {
		t.Skipf("comctl32 version 6 is not loaded in this test process (run -run TestAskWindowTaskDialog alone): %v", missing)
	}
	t.Run("result", func(t *testing.T) {
		results := make(chan string, 1)
		prompt := inWindowFixture(func(string) <-chan string { return results }, 20*time.Second, time.Second)
		d := openResultDialog(t, desktop, prompt, true)
		before := captureAlways(t, desktop, d.hwnd)
		saveResultCapture(t, "taskdialog-before", before)
		d.click(0)
		allDisabled(t, d.buttons(prompt))
		d.close() // ignored while the answer commits
		time.Sleep(300 * time.Millisecond)
		select {
		case option := <-d.answer:
			t.Fatalf("the window closed while the answer committed: %q", option)
		default:
		}
		results <- "Claude can send messages to OpenCode."
		for deadline := time.Now().Add(15 * time.Second); questionResult.Load() == nil || !questionResult.Load().showing.Load(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the result did not show")
			}
		}
		allDisabled(t, d.buttons(prompt))
		after := captureAlways(t, desktop, d.hwnd)
		if !headerChanged(before, after) {
			t.Fatal("the result sentence did not replace the TaskDialog's main instruction")
		}
		saveResultCapture(t, "taskdialog-after", after)
		if option, _ := d.waitClosed(t, 20*time.Second); option != "allow" {
			t.Fatalf("option=%q", option)
		}
		noSecondDialog(t)
	})
	t.Run("hung", func(t *testing.T) {
		const bound = 900 * time.Millisecond
		prompt := inWindowFixture(func(string) <-chan string { return make(chan string) }, bound, time.Second)
		d := openResultDialog(t, desktop, prompt, true)
		clicked := time.Now()
		d.click(0)
		allDisabled(t, d.buttons(prompt))
		option, _ := d.waitClosed(t, 20*time.Second)
		if took := time.Since(clicked); option != "allow" || took < bound {
			t.Fatalf("option=%q closed after %v, bound %v", option, took, bound)
		}
		noSecondDialog(t)
	})
}
