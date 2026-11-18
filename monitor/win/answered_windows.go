//go:build windows && !panel

package win

import (
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// AnsweredPrompt is the answered state of an open question window: an
// agent answered the question the person sees. It holds the statement
// heading, one body line, the question's details with the answerer added
// and whether Undo is offered.
type AnsweredPrompt struct {
	Heading string
	Body    string
	Details string
	Undo    bool
	// UndoCommit takes the agent's answer back when the person's own mouse
	// or keyboard chose Undo. It returns at once; its one sentence is empty
	// when the Undo applied, and the window then closes. A sentence stays
	// for the prompt's ResultHold.
	UndoCommit func() <-chan string `json:"-"`
}

// answeredUndo starts Undo for a click on the answered state's Undo button
// at target. It returns nil, and nothing happens, unless the click came
// from the person's own input and the state offers Undo.
func answeredUndo(prompt QuestionPrompt, a *AnsweredPrompt, t realInputTarget) *inWindowResult {
	if a == nil || !a.Undo || a.UndoCommit == nil {
		return nil
	}
	guarded := prompt
	guarded.RealInputOnly = true
	if guarded.Kind == "" {
		guarded.Kind = "answered"
	}
	if !realInputAnswer(guarded, t) {
		return nil
	}
	undo := a.UndoCommit
	guarded.Commit = func(string) <-chan string { return undo() }
	return beginInWindowResult(guarded, idcCancel, "", time.Now())
}

// answeredDefaultHold bounds the answered state when the prompt names no
// hold of its own.
const answeredDefaultHold = 8 * time.Second

const (
	// permissionAnsweredTimerID reads the answered state and runs its hold.
	permissionAnsweredTimerID = 3
	// answeredCloseID is the answered state's Close button.
	answeredCloseID = 40
	// answeredUndoID is the answered state's Undo button.
	answeredUndoID = 41
	// tdInformationIcon is TD_INFORMATION_ICON, MAKEINTRESOURCEW(-3).
	tdInformationIcon = uintptr(0xFFFD)
	// idiInformation is IDI_INFORMATION for LoadIconW.
	idiInformation = 32516
	// spiGetMessageDuration is SPI_GETMESSAGEDURATION.
	spiGetMessageDuration = 0x2016
)

var answeredCursorPos = user32.NewProc("GetCursorPos")

// answeredHold is the time the answered state stays: the prompt's hold, or
// the person's "Dismiss notifications after" setting when that is longer.
func answeredHold(prompt QuestionPrompt) time.Duration {
	hold := prompt.AnsweredHold
	if hold <= 0 {
		hold = answeredDefaultHold
	}
	var seconds uint32
	if ok, _, _ := systemParameters.Call(spiGetMessageDuration, 0, uintptr(unsafe.Pointer(&seconds)), 0); ok != 0 {
		if setting := time.Duration(seconds) * time.Second; setting > hold {
			hold = setting
		}
	}
	return hold
}

// answeredClock runs the answered state's hold. The time passes only while
// the pointer is away from the window and the person is not using its
// keyboard.
type answeredClock struct {
	left time.Duration
	last time.Time
}

func (c *answeredClock) tick(now time.Time, paused bool) bool {
	if !paused {
		c.left -= now.Sub(c.last)
	}
	c.last = now
	return c.left <= 0
}

// pointerOver reports whether the mouse pointer is inside hwnd's frame.
func pointerOver(hwnd uintptr) bool {
	var p struct{ X, Y int32 }
	if ok, _, _ := answeredCursorPos.Call(uintptr(unsafe.Pointer(&p))); ok == 0 {
		return false
	}
	var r rect
	if ok, _, _ := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return false
	}
	return p.X >= r.Left && p.X < r.Right && p.Y >= r.Top && p.Y < r.Bottom
}

// answeredStep reads the answered state while it has not arrived, and
// runs its hold once it shows. It reports true when the window closes.
func (d *permissionDialog) answeredStep() bool {
	if d.answered == nil {
		select {
		case a := <-d.prompt.Answered:
			d.showAnswered(a)
		default:
		}
		return false
	}
	focused := d.keyboardCues
	if fg, _, _ := inputGetForeground.Call(); fg != d.hwnd {
		focused = false
	}
	return d.answeredHold.tick(time.Now(), focused || pointerOver(d.hwnd))
}

// showAnswered redraws the open window in place as the answered state: the
// header band keeps the question's level colour, the information icon
// replaces the requester's, and Close (the default) or Undo and Close
// replace the answer buttons. It plays no sound.
func (d *permissionDialog) showAnswered(a AnsweredPrompt) {
	if d.answer != nil || d.prompt.CredentialForm != nil {
		return
	}
	permissionKillTimer.Call(d.hwnd, permissionTimerID)
	for {
		child, _, _ := permissionGetWindow.Call(d.hwnd, 5) // GW_CHILD
		if child == 0 {
			break
		}
		destroyWindowProc.Call(child)
	}
	d.freeRequesterIcon()
	d.blocks, d.buttons, d.details, d.detailToggle, d.expanded, d.overflow = nil, nil, 0, 0, false, false
	d.answered = &a
	d.footer = ""
	d.prompt.PermissionView, d.prompt.CredentialForm = nil, nil
	d.prompt.Details = a.Details
	d.prompt.Choices, d.prompt.Default, d.prompt.Dismiss = nil, "close", ""
	if a.Undo && a.UndoCommit != nil {
		d.prompt.Choices = append(d.prompt.Choices, QuestionChoice{Label: "Undo", Value: "undo"})
	}
	d.prompt.Choices = append(d.prompt.Choices, QuestionChoice{Label: "Close", Value: "close"})
	d.consentPair, d.result = false, true
	d.answeredHold = answeredClock{left: answeredHold(d.prompt), last: time.Now()}
	if err := d.buildAnswered(a); err != nil {
		d.err = err
		permissionEndDialog.Call(d.hwnd, idcCancel)
		return
	}
	d.layout(nil)
	setFocus.Call(d.item(answeredCloseID))
	sendMessage.Call(d.hwnd, permissionDMSetDefID, answeredCloseID, 0)
	permissionRedraw.Call(d.hwnd, 0, 0, 0x0001|0x0004|0x0080)
}

func (d *permissionDialog) buildAnswered(a AnsweredPrompt) error {
	add := func(text string, font int, card, header bool) error {
		h, err := d.control("STATIC", text, 0x0080, 30+len(d.blocks)) // SS_NOPREFIX
		if err != nil {
			return err
		}
		d.blocks = append(d.blocks, permissionBlock{hwnd: h, text: text, font: d.fonts[font], fontKind: font, card: card, header: header})
		return nil
	}
	if err := add(a.Heading, 1, false, true); err != nil {
		return err
	}
	var icon uintptr
	size := d.px(32)
	if hr, _, _ := permissionScaledIcon.Call(0, idiInformation, uintptr(size), uintptr(size), uintptr(unsafe.Pointer(&icon))); hr == 0 && icon != 0 {
		d.requesterIcon, d.iconOwned = icon, true
	} else {
		icon, _, _ = loadIcon.Call(0, idiInformation)
		d.requesterIcon, d.iconOwned = icon, false
	}
	if err := add(a.Body, 0, true, false); err != nil {
		return err
	}
	var err error
	if a.Details != "" {
		if d.detailToggle, err = d.control("BUTTON", "Show details", wsTabStop|0x8000|0x0100, permissionDetailsID); err != nil {
			return err
		}
	}
	if _, err = d.label("Details", permissionDetailsLabelID); err != nil {
		return err
	}
	if d.details, err = d.control("EDIT", a.Details, wsTabStop|0x0004|0x0040|0x0800|0x00200000, permissionTextID); err != nil {
		return err
	}
	showWindow.Call(d.details, 0) //unchecked: ShowWindow returns the previous visibility, not an error
	if a.Undo && a.UndoCommit != nil {
		h, err := d.control("BUTTON", "Undo", wsTabStop|0x2000, answeredUndoID)
		if err != nil {
			return err
		}
		d.buttons = append(d.buttons, h)
	}
	h, err := d.control("BUTTON", "Close", wsTabStop|0x2000|1, answeredCloseID) // BS_DEFPUSHBUTTON
	if err != nil {
		return err
	}
	d.buttons = append(d.buttons, h)
	return nil
}

const (
	tdmNavigatePage = 0x0465
	tdmUpdateIcon   = 0x0474
	tdnNavigated    = 1
)

// taskAnswered is the TaskDialog's answered page. It keeps the page's
// texts and buttons alive while the dialog shows them. Only the dialog's UI
// thread reads or writes it.
type taskAnswered struct {
	config  taskDialogConfig
	native  packedTaskDialogConfig
	buttons []taskDialogButton
	packed  []packedTaskDialogButton
	hold    answeredClock
	view    AnsweredPrompt
}

var questionAnswered atomic.Pointer[taskAnswered]

// answeredCallback is the question dialog's callback, which the answered
// page keeps.
var answeredCallback atomic.Uintptr

// taskDialogAnsweredStep reads the answered state on the TaskDialog's
// timer and navigates to its page, or runs the page's hold. It reports
// whether the timer tick was the answered state's.
func taskDialogAnsweredStep(hwnd uintptr, prompt *QuestionPrompt) bool {
	if a := questionAnswered.Load(); a != nil {
		if a.hold.tick(time.Now(), pointerOver(hwnd)) {
			sendMessage.Call(hwnd, tdmClickButton, answeredCloseID, 0)
		}
		return true
	}
	if prompt == nil || prompt.Answered == nil || prompt.CredentialForm != nil {
		return false
	}
	select {
	case view := <-prompt.Answered:
		taskDialogNavigateAnswered(hwnd, *prompt, view)
		return true
	default:
		return false
	}
}

// taskDialogNavigateAnswered moves the open TaskDialog to the answered
// page. The page starts with the question's shield-bar icon so the header
// band keeps its level colour; TDN_NAVIGATED then swaps in the information
// icon.
func taskDialogNavigateAnswered(hwnd uintptr, prompt QuestionPrompt, view AnsweredPrompt) {
	text := func(s string) *uint16 { p, _ := taskDialogText(s); return p }
	a := &taskAnswered{hold: answeredClock{left: answeredHold(prompt), last: time.Now()}, view: view}
	if view.Undo && view.UndoCommit != nil {
		a.buttons = append(a.buttons, taskDialogButton{ID: answeredUndoID, Text: text("Undo")})
	}
	a.buttons = append(a.buttons, taskDialogButton{ID: answeredCloseID, Text: text("Close")})
	instance, _, _ := getModuleHandle.Call(0)
	flags, _, _ := questionPresentationFlags(prompt)
	a.config = taskDialogConfig{
		Size: uint32(taskDialogConfigSize), Parent: syscall.Handle(prompt.parent), Flags: flags &^ tdfUseCommandLinks,
		WindowTitle: text(prompt.Title), MainIcon: questionPresentationIcon(prompt, loadSharedTaskDialogIcon(instance)),
		MainInstruction: text(view.Heading), Content: text(view.Body),
		ButtonCount: uint32(len(a.buttons)), Buttons: &a.buttons[0], DefaultButton: answeredCloseID,
		ExpandedInformation: text(view.Details), ExpandedControlText: taskDialogTextPointer("Hide details"),
		CollapsedControlText: taskDialogTextPointer("Show details"),
		Callback:             answeredCallback.Load(), CallbackData: questionDialogRef, Width: questionPresentationWidth(prompt),
	}
	a.native, a.packed = a.config.packed()
	questionAnswered.Store(a)
	sendMessage.Call(hwnd, tdmNavigatePage, 0, uintptr(unsafe.Pointer(&a.native)))
}

// taskDialogAnsweredNavigated finishes the answered page: the information
// icon replaces the question icon and the page stays topmost.
func taskDialogAnsweredNavigated(hwnd uintptr) {
	if questionAnswered.Load() == nil {
		return
	}
	sendMessage.Call(hwnd, tdmUpdateIcon, 0, tdInformationIcon) // TDIE_ICON_MAIN
	setWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
}
