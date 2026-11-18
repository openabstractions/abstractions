//go:build windows && !panel

package win

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var errPermissionViewport = errors.New("permission actions need the legacy scrolling native layout")

var (
	permissionDialogBox    = user32.NewProc("DialogBoxIndirectParamW")
	permissionEndDialog    = user32.NewProc("EndDialog")
	permissionSetTimer     = user32.NewProc("SetTimer")
	permissionKillTimer    = user32.NewProc("KillTimer")
	permissionEnableWindow = user32.NewProc("EnableWindow")
	permissionIsEnabled    = user32.NewProc("IsWindowEnabled")
	permissionGetFocus     = user32.NewProc("GetFocus")
	permissionDrawText     = user32.NewProc("DrawTextW")
	permissionBeginPaint   = user32.NewProc("BeginPaint")
	permissionEndPaint     = user32.NewProc("EndPaint")
	permissionMonitor      = user32.NewProc("MonitorFromWindow")
	permissionMonitorRect  = user32.NewProc("MonitorFromRect")
	permissionMonitorInfo  = user32.NewProc("GetMonitorInfoW")
	permissionGetSysColor  = user32.NewProc("GetSysColor")
	permissionThreadDPI    = user32.NewProc("SetThreadDpiAwarenessContext")
	permissionDPIBehavior  = user32.NewProc("SetDialogDpiChangeBehavior")
	permissionBkMode       = gdi32.NewProc("SetBkMode")
	permissionDialogProc   = syscall.NewCallback(permissionDialogDispatch)
	activePermissionDialog atomic.Uintptr
	permissionOccurrence   atomic.Uint64
	permissionDialogs      = struct {
		sync.Mutex
		pending map[uintptr]*permissionDialog
		windows map[uintptr]*permissionDialog
	}{pending: map[uintptr]*permissionDialog{}, windows: map[uintptr]*permissionDialog{}}
)

const (
	permissionWMClose        = 0x0010
	permissionWMInit         = 0x0110
	permissionWMTimer        = 0x0113
	permissionWMNotify       = 0x004e
	permissionWMPaint        = 0x000f
	permissionWMErase        = 0x0014
	permissionWMNCDestroy    = 0x0082
	permissionWMDPI          = 0x02e0
	permissionDetailsID      = 20
	permissionTextID         = 21
	permissionOverflowID     = 22
	permissionFooterID       = 23
	permissionDetailsLabelID = 24
	permissionOverflowLabel  = 25
	permissionTimerID        = 1
	// permissionResultTimerID advances a committed answer's result.
	permissionResultTimerID  = 2
	permissionDMSetDefID     = 0x0401
	permissionDMGetDefID     = 0x0400
	permissionDIP            = 96
	permissionDrawWrap       = 0x0010 | 0x0800 // DT_WORDBREAK | DT_NOPREFIX
	permissionDrawCalc       = 0x0400
	permissionButtonGetState = 0x00f2
	permissionCDPrePaint     = 1
	permissionCDSkipDefault  = 4
	permissionNMCustomDraw   = uint32(0xfffffff4) // NM_FIRST - 12
)

func windowsVersion() *windows.OsVersionInfoEx { return windows.RtlGetVersion() }

// modernPermissionFor selects this dialog, the one owner of OpenAbstractions'
// popup style on Windows 11: the header band in the level's colour, the
// title bar and border in that colour with square corners, and one font set.
// It draws only Asks Book occurrences: permission questions and
// OpenAbstractions' own questions through the Book (keeping an app that added
// itself, Setup's question). Reports and failures go elsewhere.
// An application's own choice (AppChoice) keeps the TaskDialog's command
// links, which tell its plain app text apart from OpenAbstractions' asks.
// RtlGetVersion ignores ProductName and manifest version aliases. Server and
// missing/unknown version evidence retain the existing TaskDialog renderer,
// whose frame popupFrameTheme paints the same way.
func modernPermissionFor(prompt QuestionPrompt, version *windows.OsVersionInfoEx) bool {
	return !prompt.AppChoice && version != nil && version.ProductType == 1 &&
		version.MajorVersion == 10 && version.MinorVersion == 0 && version.BuildNumber >= 22000
}

type permissionMonitorRecord struct {
	Size          uint32
	Monitor, Work rect
	Flags         uint32
}

type permissionPaintRecord struct {
	DC                 uintptr
	Erase              int32
	Paint              rect
	Restore, IncUpdate int32
	Reserved           [32]byte
}

type permissionNotifyHeader struct {
	From, ID uintptr
	Code     uint32
}

type permissionCustomDraw struct {
	Header permissionNotifyHeader
	Stage  uint32
	DC     uintptr
	Bounds rect
	Item   uintptr
	State  uint32
	Param  uintptr
}

type permissionBlock struct {
	hwnd     uintptr
	text     string
	font     uintptr
	fontKind int
	card     bool
	header   bool
	bounds   rect
}

type permissionDialog struct {
	credential                   *credentialControls
	prompt                       QuestionPrompt
	result                       bool
	answer                       *inWindowResult
	footer                       string
	hwnd                         uintptr
	start                        time.Time
	dpi                          int
	err                          error
	blocks                       []permissionBlock
	buttons                      []uintptr
	details, detailToggle        uintptr
	expanded, overflow           bool
	card, action                 rect
	iconBounds                   rect
	requesterIcon                uintptr
	iconOwned, dark, consentPair bool
	iconFailed                   bool
	colors                       permissionColors
	fonts                        []uintptr
	background, cardBrush        uintptr
	contrast                     bool
	// keyboardCues is set once the person used the keyboard in this window;
	// until then every control hides its focus mark. cuesOwned marks the
	// point after which the window's own cue state is in force.
	keyboardCues                    bool
	cuesOwned                       atomic.Bool
	bgColor, cardColor, ink, border uint32
	// answered is the answered state once it shows; answeredHold runs
	// its time.
	answered     *AnsweredPrompt
	answeredHold answeredClock
}

// The modal dialog uses EndDialog. It never posts WM_QUIT or borrows the
// resident Window class whose destruction terminates the tray message loop.
// The lParam is a bounded occurrence key, keeping Go pointers out of Win32.
func showPermissionDialog(prompt QuestionPrompt, result bool) (string, error) {
	if len(prompt.Choices) == 0 || len(prompt.Choices) > 128 {
		return "", fmt.Errorf("question requires between 1 and 128 answer options")
	}
	texts := []string{prompt.Title, prompt.Instruction, prompt.Content, prompt.Details, prompt.Footer}
	if v := prompt.PermissionView; v != nil {
		texts = append(texts, v.Question, v.Requester, v.Publisher, v.Scope, v.Effects)
		if v.Warning != nil {
			texts = append(texts, *v.Warning)
		}
	}
	for _, c := range prompt.Choices {
		if c.Label == "" || c.Value == "" {
			return "", fmt.Errorf("question options require display labels and values")
		}
		texts = append(texts, c.Label, c.Value)
	}
	for _, text := range texts {
		if _, err := syscall.UTF16FromString(text); err != nil {
			return "", fmt.Errorf("encode permission text: %w", err)
		}
	}
	var previous uintptr
	if permissionThreadDPI.Find() == nil {
		previous, _, _ = permissionThreadDPI.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2 (-4)
		if previous != 0 {
			defer permissionThreadDPI.Call(previous)
		}
	}
	d := &permissionDialog{prompt: prompt, result: result, footer: permissionVisibleFooter(prompt, result), dpi: 96}
	key := uintptr(permissionOccurrence.Add(1))
	permissionDialogs.Lock()
	permissionDialogs.pending[key] = d
	permissionDialogs.Unlock()
	defer func() {
		permissionDialogs.Lock()
		delete(permissionDialogs.pending, key)
		permissionDialogs.Unlock()
	}()
	template := permissionTemplate()
	instance, _, _ := getModuleHandle.Call(0)
	selected, _, callErr := permissionDialogBox.Call(instance, uintptr(unsafe.Pointer(&template[0])), prompt.parent, permissionDialogProc, key)
	d.joinCredential()
	runtime.KeepAlive(template)
	runtime.KeepAlive(d)
	// The answered state ends as a close: it answers nothing.
	if d.answered != nil {
		return "", nil
	}
	if d.err != nil {
		return "", d.err
	}
	if selected == ^uintptr(0) {
		return "", fmt.Errorf("show Windows 11 permission dialog: %w", callErr)
	}
	if selected == 0 {
		return "", fmt.Errorf("show Windows 11 permission dialog: invalid native owner")
	}
	index := int(selected) - firstQuestionButton
	if index >= 0 && index < len(prompt.Choices) {
		return prompt.Choices[index].Value, nil
	}
	if !result && selected == idcCancel {
		return prompt.Dismiss, nil
	}
	return "", nil
}

// DLGTEMPLATE is WORD-packed, with a DWORD-aligned start. There are no
// template controls or DS_SETFONT: all control geometry uses one pixel scaler.
func permissionTemplate() [6]uint32 {
	var words [6]uint32
	bytes := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), 24)
	binary.LittleEndian.PutUint32(bytes, 0x80000000|0x00c00000|0x00080000|0x00000080|0x02000000)
	binary.LittleEndian.PutUint16(bytes[14:], 300)
	binary.LittleEndian.PutUint16(bytes[16:], 200)
	return words
}

func permissionDialogDispatch(hwnd, msg, wparam, lparam uintptr) uintptr {
	permissionDialogs.Lock()
	d := permissionDialogs.windows[hwnd]
	if msg == permissionWMInit {
		d = permissionDialogs.pending[lparam]
		if d != nil {
			permissionDialogs.windows[hwnd] = d
		}
	}
	permissionDialogs.Unlock()
	if d == nil {
		return 0
	}
	switch msg {
	case permissionWMInit:
		d.hwnd = hwnd
		activePermissionDialog.Store(hwnd)
		if err := d.initialize(); err != nil {
			d.err = err
			permissionEndDialog.Call(hwnd, ^uintptr(0))
			return 1
		}
		return 0 // Focus was explicitly set while answers are unarmed.
	case wmCommand:
		id := int32(wparam & 0xffff)
		if d.credentialCommand(id, wparam>>16) {
			return 1
		}
		if (wparam >> 16) != 0 {
			return 0
		}
		if d.answered != nil {
			switch id {
			case idcCancel, answeredCloseID:
				permissionEndDialog.Call(hwnd, idcCancel)
			case answeredUndoID:
				if d.answer != nil {
					return 1
				}
				var undoButton uintptr
				if len(d.buttons) > 0 {
					undoButton = d.buttons[0]
				}
				if r := answeredUndo(d.prompt, d.answered, realInputTargetOn(hwnd, undoButton, false, "Undo")); r != nil {
					permissionKillTimer.Call(hwnd, permissionAnsweredTimerID)
					d.answer = r
					for _, button := range d.buttons {
						permissionEnableWindow.Call(button, 0)
					}
					setFocus.Call(d.hwnd)
					permissionSetTimer.Call(d.hwnd, permissionResultTimerID, 100, 0)
				}
			case permissionDetailsID:
				d.expanded = !d.expanded
				label := "Show details"
				if d.expanded {
					label = "Hide details"
				}
				setWindowText.Call(d.detailToggle, uintptr(unsafe.Pointer(utf16(label))))
				d.layout(nil)
			}
			return 1
		}
		switch id {
		case idcCancel:
			if d.answer != nil {
				d.closeResult()
				return 1
			}
			d.cancelCredential()
			permissionEndDialog.Call(hwnd, idcCancel)
		case permissionDetailsID:
			d.expanded = !d.expanded
			label := "Show details"
			if d.expanded {
				label = "Hide details"
			}
			setWindowText.Call(d.detailToggle, uintptr(unsafe.Pointer(utf16(label))))
			d.layout(nil)
		default:
			if d.answer != nil {
				return 1
			}
			index := int(id) - firstQuestionButton
			if permissionAnswerAllowed(d.result, time.Since(d.start), index, len(d.prompt.Choices)) {
				if !d.result && !realInputAnswer(d.prompt, realInputTargetOn(hwnd, d.buttons[index],
					permissionDefaultButton(d.prompt, d.result) == id, permissionChoiceLabel(d.prompt.Choices[index], d.consentPair))) {
					return 1
				}
				if d.prompt.CredentialForm != nil && d.prompt.Choices[index].Value == "allow" {
					if err := d.startCredential(uintptr(id)); err != nil {
						setWindowText.Call(d.credential.status, uintptr(unsafe.Pointer(utf16(err.Error()))))
						d.updateCredentialAllow()
						return 1
					}
					return 1
				}
				if !d.result && questionCommits(d.prompt, index) {
					d.beginResult(id, index)
					return 1
				}
				d.cancelCredential()
				permissionEndDialog.Call(hwnd, uintptr(id))
			}
		}
		return 1
	case permissionWMOwnCues:
		d.hideFocusCues()
		d.cuesOwned.Store(true)
		return 1
	case permissionWMUpdateUIState:
		if d.cuesOwned.Load() && wparam&0xffff == 2 && (wparam>>16)&permissionUISFHideFocus != 0 { // UIS_CLEAR
			d.keyboardCues = true
		}
		return 0
	case permissionWMClose:
		if d.answered != nil {
			permissionEndDialog.Call(hwnd, idcCancel)
			return 1
		}
		if d.answer != nil {
			d.closeResult()
			return 1
		}
		d.cancelCredential()
		permissionEndDialog.Call(hwnd, idcCancel)
		return 1
	case credentialWMComplete:
		if done, err := d.finishCredential(); done && err == nil {
			permissionEndDialog.Call(hwnd, d.credential.choice)
		}
		return 1
	case permissionWMTimer:
		if wparam == permissionResultTimerID && d.answer != nil {
			d.resultStep()
			return 1
		}
		if wparam == permissionAnsweredTimerID {
			if d.answeredStep() {
				permissionEndDialog.Call(hwnd, idcCancel)
			}
			return 1
		}
		if wparam == permissionTimerID && time.Since(d.start) >= questionArmDelay*time.Millisecond {
			armRealInput()
			for _, button := range d.buttons {
				permissionEnableWindow.Call(button, 1)
			}
			d.updateCredentialAllow()
			permissionKillTimer.Call(hwnd, permissionTimerID)
			def := permissionDefaultButton(d.prompt, d.result)
			sendMessage.Call(hwnd, permissionDMSetDefID, uintptr(def), 0)
			if focus, _, _ := permissionGetFocus.Call(); focus == d.cancelButton() || focus == hwnd || focus == 0 {
				setFocus.Call(d.item(int(def)))
			}
		}
		return 1
	case permissionWMDPI:
		if lparam != 0 && int(wparam&0xffff) >= 96 {
			d.dpi = int(wparam & 0xffff)
			d.replaceFonts()
			d.loadRequesterIcon()
			d.layout((*rect)(nativePointer(lparam)))
		}
		return 1
	case wmThemeChanged, wmSettingChange:
		d.palette()
		d.frameTheme()
		d.retheme()
		permissionRedraw.Call(hwnd, 0, 0, 0x0001|0x0004|0x0080) // INVALIDATE | ERASE | ALLCHILDREN
		return 1
	case permissionWMPaint:
		var paint permissionPaintRecord
		dc, _, _ := permissionBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		d.paint(dc)
		permissionEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 1
	case permissionWMErase:
		d.paint(wparam)
		return 1
	case wmCtlColorStatic, wmCtlColorEdit:
		setTextColor.Call(wparam, uintptr(d.ink))
		color, brush := d.bgColor, d.background
		for _, b := range d.blocks {
			if b.hwnd == lparam && b.header {
				color, brush = d.cardColor, d.cardBrush
				setTextColor.Call(wparam, uintptr(d.colors.headerText))
				break
			}
		}
		setBkColor.Call(wparam, uintptr(color))
		return brush
	case permissionWMNotify:
		if lparam != 0 && !d.contrast {
			draw := (*permissionCustomDraw)(nativePointer(lparam))
			if draw.Header.Code == permissionNMCustomDraw && draw.Stage == permissionCDPrePaint && d.isButton(draw.Header.From) {
				d.paintButton(draw)
				// Dialog procedures return TRUE and place notification results
				// in DWLP_MSGRESULT, rather than returning CDRF_SKIPDEFAULT.
				if setWindowLong.Find() == nil {
					setWindowLong.Call(hwnd, 0, permissionCDSkipDefault)
				}
				return 1
			}
		}
	case permissionWMNCDestroy:
		d.cancelCredential()
		permissionKillTimer.Call(hwnd, permissionTimerID)
		permissionKillTimer.Call(hwnd, permissionResultTimerID)
		permissionKillTimer.Call(hwnd, permissionAnsweredTimerID)
		d.freeResources()
		activePermissionDialog.CompareAndSwap(hwnd, 0)
		permissionDialogs.Lock()
		delete(permissionDialogs.windows, hwnd)
		permissionDialogs.Unlock()
	}
	return 0
}

func (d *permissionDialog) initialize() error {
	setWindowText.Call(d.hwnd, uintptr(unsafe.Pointer(utf16(d.prompt.Title))))
	if dpiForWindow.Find() == nil {
		if dpi, _, _ := dpiForWindow.Call(d.hwnd); dpi >= 96 {
			d.dpi = int(dpi)
		}
	}
	// Opt out of Dialog Manager's automatic control/font scaling. Our measured
	// layout owns WM_DPICHANGED and rebuilds every control exactly once.
	if permissionDPIBehavior.Find() == nil {
		permissionDPIBehavior.Call(d.hwnd, 1, 1)
	}
	d.palette()
	d.replaceFonts()
	d.consentPair = !d.result && d.prompt.CredentialForm == nil && permissionConsentPair(d.prompt.Choices)
	instance, _, _ := getModuleHandle.Call(0)
	sendMessage.Call(d.hwnd, 0x0080, 0, loadSharedTaskDialogIcon(instance)) // WM_SETICON / ICON_SMALL
	d.frameTheme()
	add := func(text string, font int, card bool) error {
		if text == "" {
			return nil
		}
		h, err := d.control("STATIC", text, 0x0080, 30+len(d.blocks)) // SS_NOPREFIX
		if err != nil {
			return err
		}
		d.blocks = append(d.blocks, permissionBlock{hwnd: h, text: text, font: d.fonts[font], fontKind: font, card: card})
		return nil
	}
	// A result opens on its header band, as a question does; the title bar
	// names the program.
	heading := d.prompt.Instruction
	if v := d.prompt.PermissionView; v != nil && v.Question != "" {
		heading = v.Question
	}
	if err := add(heading, 1, false); err != nil {
		return err
	}
	if heading != "" {
		d.blocks[len(d.blocks)-1].header = true
	}
	if v := d.prompt.PermissionView; v != nil {
		d.loadRequesterIcon()
		if err := add(v.Requester, 2, true); err != nil {
			return err
		}
		if err := add(v.Publisher, 0, true); err != nil {
			return err
		}
		if err := add(strings.TrimSpace(v.Scope+"\n\n"+v.Effects), 0, false); err != nil {
			return err
		}
	} else {
		if err := add(d.prompt.Content, 0, false); err != nil {
			return err
		}
	}
	// A read-only multiline Edit supplies native scrolling and keyboard text
	// access for exact details and for arbitrarily long visible permission text.
	// The toggle comes first, as it sits above the details it opens.
	var err error
	if d.prompt.Details != "" {
		d.detailToggle, err = d.control("BUTTON", "Show details", wsTabStop|0x8000|0x0100, permissionDetailsID) // BS_FLAT | BS_LEFT
		if err != nil {
			return err
		}
	}
	if _, err = d.label("Details", permissionDetailsLabelID); err != nil {
		return err
	}
	d.details, err = d.control("EDIT", d.prompt.Details, wsTabStop|0x0004|0x0040|0x0800|0x00200000, permissionTextID)
	if err != nil {
		return err
	}
	showWindow.Call(d.details, 0) //unchecked: ShowWindow returns the previous visibility, not an error
	for i, choice := range d.prompt.Choices {
		style := uint32(wsTabStop | 0x2000) // BS_MULTILINE
		if permissionDefaultButton(d.prompt, d.result) == int32(firstQuestionButton+i) {
			style |= 1
		}
		h, err := d.control("BUTTON", permissionChoiceLabel(choice, d.consentPair), style, firstQuestionButton+i)
		if err != nil {
			return err
		}
		d.buttons = append(d.buttons, h)
		if !d.result {
			permissionEnableWindow.Call(h, 0)
		}
	}
	if err := d.createCredentialForm(); err != nil {
		return err
	}
	if permissionNeedsDismissButton(d.prompt, d.consentPair, d.result) {
		if _, err = d.control("BUTTON", "Cancel", wsTabStop|0x2000, idcCancel); err != nil {
			return err
		}
	}
	d.layout(nil)
	if d.err != nil {
		return d.err
	}
	d.start = time.Now() // monotonic; never take arming time from window messages
	if !d.result {
		if timer, _, callErr := permissionSetTimer.Call(d.hwnd, permissionTimerID, 50, 0); timer == 0 {
			return fmt.Errorf("arm permission controls: %w", callErr)
		}
	}
	setWindowPos.Call(d.hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	initial := d.cancelButton()
	if initial == 0 {
		initial = d.hwnd
	}
	setFocus.Call(initial)
	// A disabled safe default ignores Enter before the monotonic arm delay.
	sendMessage.Call(d.hwnd, permissionDMSetDefID, uintptr(permissionDefaultButton(d.prompt, d.result)), 0)
	d.hideFocusCues()
	postMessage.Call(d.hwnd, permissionWMOwnCues, 0, 0)
	if !d.result {
		if d.prompt.OnShown != nil {
			d.prompt.OnShown()
		}
		d.prompt.chime.ring() // the question is now shown; a result dialog stays silent
		if d.prompt.Answered != nil {
			permissionSetTimer.Call(d.hwnd, permissionAnsweredTimerID, 100, 0)
		}
	}
	return nil
}

// loadRequesterIcon (re)extracts the requester's icon at the layout's 32 DIP
// size for the current DPI, freeing the previous one. A program whose icon
// failed or timed out once is not read again for this dialog, so a DPI change
// cannot start another stuck extraction.
func (d *permissionDialog) loadRequesterIcon() {
	v := d.prompt.PermissionView
	if v == nil {
		return
	}
	d.freeRequesterIcon()
	program := v.RequesterProgram
	if d.iconFailed {
		program = ""
	}
	var fromProgram bool
	d.requesterIcon, d.iconOwned, fromProgram = permissionRequesterIcon(program, d.px(32))
	if program != "" && !fromProgram {
		d.iconFailed = true
	}
}

func (d *permissionDialog) freeRequesterIcon() {
	if d.iconOwned && d.requesterIcon != 0 {
		permissionDestroyIcon.Call(d.requesterIcon)
	}
	d.requesterIcon, d.iconOwned = 0, false
}

// beginResult commits the answer at index while the window stays open: every
// button is disabled, and the result timer shows the sentence and closes.
func (d *permissionDialog) beginResult(id int32, index int) {
	d.answer = beginInWindowResult(d.prompt, id, d.prompt.Choices[index].Value, time.Now())
	for _, button := range d.buttons {
		permissionEnableWindow.Call(button, 0)
	}
	if cancel := d.cancelButton(); cancel != 0 {
		permissionEnableWindow.Call(cancel, 0)
	}
	// Focus stays in the window, so Escape reaches it once the result shows.
	setFocus.Call(d.hwnd)
	permissionSetTimer.Call(d.hwnd, permissionResultTimerID, 100, 0)
}

// resultStep shows the result sentence in the question line's place, or
// closes the window with the person's choice.
func (d *permissionDialog) resultStep() {
	step, sentence := d.answer.step(time.Now())
	switch step {
	case inWindowShow:
		d.showResult(sentence)
	case inWindowClose:
		d.endResult()
	}
}

// closeResult is Escape, the close box or a dismissal after an answer: it
// closes once the result shows and is ignored while the answer commits.
func (d *permissionDialog) closeResult() {
	if d.answer.closable() {
		d.endResult()
	}
}

func (d *permissionDialog) endResult() {
	permissionKillTimer.Call(d.hwnd, permissionResultTimerID)
	permissionEndDialog.Call(d.hwnd, uintptr(d.answer.button))
}

func (d *permissionDialog) showResult(sentence string) {
	if len(d.blocks) == 0 {
		return
	}
	index := 0
	for i, b := range d.blocks {
		if b.header {
			index = i
			break
		}
	}
	b := &d.blocks[index]
	b.text = sentence
	setWindowText.Call(b.hwnd, uintptr(unsafe.Pointer(utf16(sentence))))
	d.layout(nil)
}

func permissionAnswerAllowed(result bool, elapsed time.Duration, index, count int) bool {
	return index >= 0 && index < count && (result || elapsed >= questionArmDelay*time.Millisecond)
}

// editText is text for a multiline EDIT control, which breaks lines only at
// CR LF: a bare line feed would run the details together on one line.
func editText(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
}

func (d *permissionDialog) control(class, text string, style uint32, id int) (uintptr, error) {
	if class == "EDIT" {
		text = editText(text)
	}
	instance, _, _ := getModuleHandle.Call(0)
	h, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(utf16(class))), uintptr(unsafe.Pointer(utf16(text))),
		uintptr(wsChild|wsVisible|style), 0, 0, 1, 1, d.hwnd, uintptr(id), instance, 0)
	if h == 0 {
		return 0, fmt.Errorf("create permission %s control: %w", class, err)
	}
	sendMessage.Call(h, wmSetFont, d.fonts[0], 1)
	if !d.keyboardCues {
		sendMessage.Call(h, permissionWMUpdateUIState, permissionHideFocusCues, 0)
	}
	d.controlTheme(h, class)
	return h, nil
}

const (
	permissionWMChangeUIState = 0x0127
	permissionWMUpdateUIState = 0x0128
	// permissionHideFocusCues is MAKEWPARAM(UIS_SET, UISF_HIDEFOCUS).
	permissionHideFocusCues = 1 | permissionUISFHideFocus<<16
	// permissionWMOwnCues runs after the dialog manager set its first cue
	// state from the session's last input.
	permissionWMOwnCues = 0x8000 + 0x46
)

// hideFocusCues hides the focus mark on the window and every control,
// whatever the session's last input was, until the person uses the keyboard
// in this window.
func (d *permissionDialog) hideFocusCues() {
	if d.keyboardCues {
		return
	}
	sendMessage.Call(d.hwnd, permissionWMChangeUIState, permissionHideFocusCues, 0)
	// A control keeps the cue state it took at creation when the window's
	// own state is unchanged; each one is told directly.
	child, _, _ := permissionGetWindow.Call(d.hwnd, 5) // GW_CHILD
	for child != 0 {
		sendMessage.Call(child, permissionWMUpdateUIState, permissionHideFocusCues, 0)
		child, _, _ = permissionGetWindow.Call(child, 2) // GW_HWNDNEXT
	}
}

var permissionGetWindow = user32.NewProc("GetWindow")

var permissionSetWindowTheme = windows.NewLazySystemDLL("uxtheme.dll").NewProc("SetWindowTheme")

// controlTheme gives an Edit's scroll bar and a combo box the system's dark
// theme in the dark app theme. A failure keeps the light look.
func (d *permissionDialog) controlTheme(h uintptr, class string) {
	themes := map[string]string{"EDIT": "DarkMode_Explorer", "COMBOBOX": "DarkMode_CFD"}
	theme, ok := themes[class]
	if !ok || h == 0 || permissionSetWindowTheme.Find() != nil {
		return
	}
	var name *uint16 // the default light theme
	if d.dark && !d.contrast {
		name = utf16(theme)
	}
	permissionSetWindowTheme.Call(h, uintptr(unsafe.Pointer(name)), 0) //unchecked: a theme that fails to load keeps the light look
}

// retheme applies controlTheme again after the app theme changed.
func (d *permissionDialog) retheme() {
	d.controlTheme(d.overflowControl(), "EDIT")
	d.controlTheme(d.details, "EDIT")
	if c := d.credential; c != nil {
		d.controlTheme(c.key, "EDIT")
		d.controlTheme(c.budget, "COMBOBOX")
	}
}

// label creates a hidden STATIC that names the control created right after it.
// Windows reads an Edit's accessible name from the static label before it in
// the z-order; the visible layout needs no caption for these Edits.
func (d *permissionDialog) label(text string, id int) (uintptr, error) {
	h, err := d.control("STATIC", text, 0x0080, id) // SS_NOPREFIX
	if err == nil {
		showWindow.Call(h, 0) //unchecked: ShowWindow returns the previous visibility, not an error
	}
	return h, err
}

// readingOrder is every child control in the order the popup shows it, top
// to bottom: header and body text, the scrolling body, the credential form,
// the details toggle and details, the footer, then the answers and Cancel.
// The z-order follows it, which gives Tab and screen readers the same order
// a person reads.
func (d *permissionDialog) readingOrder() []uintptr {
	var order []uintptr
	for _, b := range d.blocks {
		order = append(order, b.hwnd)
	}
	order = append(order, d.item(permissionOverflowLabel), d.overflowControl())
	if c := d.credential; c != nil {
		order = append(order, c.label, c.key, c.getKey, c.budgetLabel, c.budget, c.status)
	}
	order = append(order, d.detailToggle, d.item(permissionDetailsLabelID), d.details, d.item(permissionFooterID))
	order = append(order, d.buttons...)
	return append(order, d.cancelButton())
}

func (d *permissionDialog) orderControls() {
	previous := uintptr(0) // HWND_TOP
	for _, h := range d.readingOrder() {
		if h == 0 {
			continue
		}
		//unchecked: z-order sets only the accessible reading order; a control left in place keeps its creation order
		setWindowPos.Call(h, previous, 0, 0, 0, 0, swpNoMove|swpNoSize|0x0010) // SWP_NOACTIVATE
		previous = h
	}
}

func (d *permissionDialog) px(n int) int { return (n*d.dpi + 48) / 96 }

func (d *permissionDialog) replaceFonts() {
	old := d.fonts
	d.fonts = nil
	for _, pair := range [][2]int{{14, 400}, {18, 600}, {16, 600}} {
		h, _, _ := createFont.Call(uintptr(-d.px(pair[0])), 0, 0, 0, uintptr(pair[1]), 0, 0, 0,
			defaultCharSet, 0, 0, clearTypeQuality, 0, uintptr(unsafe.Pointer(utf16("Segoe UI"))))
		d.fonts = append(d.fonts, h)
	}
	for i := range d.blocks {
		font := d.blocks[i].fontKind
		d.blocks[i].font = d.fonts[font]
		sendMessage.Call(d.blocks[i].hwnd, wmSetFont, d.fonts[font], 1)
	}
	for _, h := range append(append([]uintptr{d.details, d.detailToggle, d.cancelButton(), d.item(permissionFooterID)}, d.buttons...), d.overflowControl()) {
		if h != 0 {
			sendMessage.Call(h, wmSetFont, d.fonts[0], 1)
		}
	}
	for _, h := range old {
		if h != 0 {
			permissionDeleteObject.Call(h)
		}
	}
}

func (d *permissionDialog) measure(text string, font uintptr, width int) int {
	if text == "" {
		return 0
	}
	r := d.measureBounds(text, font, width)
	return max(d.px(20), int(r.Bottom-r.Top))
}

func (d *permissionDialog) measureBounds(text string, font uintptr, width int) rect {
	if text == "" {
		return rect{}
	}
	dc, _, _ := permissionGetDC.Call(d.hwnd)
	defer permissionReleaseDC.Call(d.hwnd, dc)
	previous, _, _ := permissionSelectObject.Call(dc, font)
	defer permissionSelectObject.Call(dc, previous)
	r := rect{Right: int32(width)}
	u, _ := syscall.UTF16FromString(text)
	permissionDrawText.Call(dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&r)), permissionDrawWrap|permissionDrawCalc)
	return r
}

// measureEditText is the height a multiline Edit of width needs for text: it
// breaks long words as the Edit does and leaves room for its scroll bar.
func (d *permissionDialog) measureEditText(text string, width int) int {
	if text == "" {
		return 0
	}
	dc, _, _ := permissionGetDC.Call(d.hwnd)
	defer permissionReleaseDC.Call(d.hwnd, dc)
	previous, _, _ := permissionSelectObject.Call(dc, d.fonts[0])
	defer permissionSelectObject.Call(dc, previous)
	r := rect{Right: int32(max(1, width-d.px(28)))}
	u, _ := syscall.UTF16FromString(text)
	permissionDrawText.Call(dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&r)), permissionDrawWrap|permissionDrawCalc|0x2000) // DT_EDITCONTROL
	return int(r.Bottom - r.Top)
}

func (d *permissionDialog) workArea(suggested *rect) rect {
	monitor, _, _ := permissionMonitor.Call(d.hwnd, 2)
	if suggested != nil {
		monitor, _, _ = permissionMonitorRect.Call(uintptr(unsafe.Pointer(suggested)), 2)
	}
	info := permissionMonitorRecord{Size: uint32(unsafe.Sizeof(permissionMonitorRecord{}))}
	if ok, _, _ := permissionMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		return info.Work
	}
	return rect{Right: 1024, Bottom: 768}
}

func (d *permissionDialog) layout(suggested *rect) {
	work := d.workArea(suggested)
	maxWidth := int(work.Right-work.Left) - d.px(32)
	width := min(d.px(560), maxWidth)
	if d.credential != nil && width < d.px(340) {
		d.err = errPermissionViewport
		permissionEndDialog.Call(d.hwnd, ^uintptr(0))
		return
	}
	pad, gap := d.px(20), d.px(12)
	contentWidth := max(1, width-2*pad)
	var outer, client rect
	getWindowRect.Call(d.hwnd, uintptr(unsafe.Pointer(&outer)))
	getClientRect.Call(d.hwnd, uintptr(unsafe.Pointer(&client)))
	frameW := int(outer.Right - outer.Left - client.Right)
	frameH := int(outer.Bottom - outer.Top - client.Bottom)
	maxHeight := int(work.Bottom-work.Top) - d.px(32) - frameH
	// Every answer remains present. Long/unknown options which cannot fit the
	// work area use the retained TaskDialog instead of clipping or hiding them.
	buttonWidths := make([]int, 0, len(d.buttons)+1)
	for _, choice := range d.prompt.Choices {
		label := permissionChoiceLabel(choice, d.consentPair)
		labelWidth := d.measureWidth(label)
		w := max(d.px(100), min(contentWidth, labelWidth+d.px(28)))
		if d.consentPair {
			w = (contentWidth - d.px(8)) / 2
		}
		if labelWidth+d.px(16) > w || d.measure(label, d.fonts[0], w-d.px(16)) > d.px(28) {
			d.err = errPermissionViewport
			permissionEndDialog.Call(d.hwnd, ^uintptr(0))
			return
		}
		buttonWidths = append(buttonWidths, w)
	}
	if permissionNeedsDismissButton(d.prompt, d.consentPair, d.result) {
		buttonWidths = append(buttonWidths, d.px(100))
	}
	labels := make([]int, 0, len(buttonWidths))
	for _, choice := range d.prompt.Choices {
		labels = append(labels, d.measureWidth(permissionChoiceLabel(choice, d.consentPair)))
	}
	if len(labels) < len(buttonWidths) {
		labels = append(labels, d.measureWidth("Cancel"))
	}
	buttonWidths = permissionEqualWidths(buttonWidths, labels, contentWidth, d.px(8), d.px(28))
	positions, actionHeight := permissionButtonLayout(buttonWidths, contentWidth, d.px(8), d.px(40))
	actionHeight += pad * 2
	toggleHeight := 0
	if d.detailToggle != 0 {
		toggleHeight = d.px(28) + gap
	}
	footerHeight := d.measure(d.footer, d.fonts[0], contentWidth)
	reserved := permissionReservedHeight(actionHeight, footerHeight, toggleHeight, gap)
	reserved += d.credentialHeight(width)
	detailsHeight := 0
	if d.expanded {
		detailsHeight = min(d.px(180), max(0, maxHeight/3))
	}
	bodyLimit, fits := permissionTextBudget(maxHeight, reserved, pad, gap, detailsHeight, d.px(80))
	if !fits {
		d.err = errPermissionViewport
		permissionEndDialog.Call(d.hwnd, ^uintptr(0))
		return
	}
	y := 0
	wideBody := false
	d.card = rect{}
	d.iconBounds = rect{}
	for i := range d.blocks {
		b := &d.blocks[i]
		w, x := contentWidth, pad
		if b.card {
			w -= d.px(48)
			x += d.px(48)
		}
		if b.header {
			d.card = rect{Top: int32(y), Right: int32(width)}
			y += pad
		}
		if b.card && (i == 0 || !d.blocks[i-1].card) {
			d.iconBounds = rect{Left: int32(pad), Top: int32(y), Right: int32(pad + d.px(32)), Bottom: int32(y + d.px(32))}
		}
		measured := d.measureBounds(b.text, b.font, w)
		if int(measured.Right-measured.Left) > w {
			wideBody = true
		}
		h := max(d.px(20), int(measured.Bottom-measured.Top))
		b.bounds = rect{Left: int32(x), Top: int32(y), Right: int32(x + w), Bottom: int32(y + h)}
		y += h
		if b.header {
			y += pad
			d.card.Bottom = int32(y)
		}
		if b.card && (i+1 == len(d.blocks) || !d.blocks[i+1].card) {
			y = max(y, int(d.iconBounds.Bottom))
		}
		if b.card && i+1 < len(d.blocks) && d.blocks[i+1].card {
			y += d.px(4)
		} else {
			y += gap
		}
	}
	d.overflow = wideBody || y > bodyLimit+pad
	if d.overflow {
		// The exact full visible content is retained in a selectable, scrollable
		// Edit; no requester, qualifier, publisher or effect is truncated away.
		all := make([]string, 0, len(d.blocks))
		for _, b := range d.blocks {
			if !b.header {
				all = append(all, b.text)
			}
		}
		h := d.ensureOverflow(strings.Join(all, "\r\n\r\n"))
		for _, b := range d.blocks {
			if !b.header {
				showWindow.Call(b.hwnd, 0)
			} else {
				r := b.bounds
				moveWindow.Call(b.hwnd, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 1)
				showWindow.Call(b.hwnd, 1)
			}
		}
		bodyTop := max(pad, int(d.card.Bottom)+gap)
		// The scrolling Edit takes the height its text needs, up to the
		// budget; a long unbroken path no longer opens an empty maximum.
		y = min(pad+bodyLimit, bodyTop+d.measureEditText(strings.Join(all, "\r\n\r\n"), contentWidth)+d.px(12))
		if y-bodyTop < d.px(40) {
			d.err = errPermissionViewport
			permissionEndDialog.Call(d.hwnd, ^uintptr(0))
			return
		}
		moveWindow.Call(h, uintptr(pad), uintptr(bodyTop), uintptr(contentWidth), uintptr(y-bodyTop), 1)
		showWindow.Call(h, 1)
	} else {
		if h := d.overflowControl(); h != 0 {
			showWindow.Call(h, 0)
		}
		for _, b := range d.blocks {
			r := b.bounds
			sendMessage.Call(b.hwnd, wmSetFont, b.font, 0)
			moveWindow.Call(b.hwnd, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 1)
			showWindow.Call(b.hwnd, 1)
		}
	}
	y = d.layoutCredentialForm(y, width)
	if d.detailToggle != 0 {
		width := max(d.measureWidth("Show details"), d.measureWidth("Hide details")) + d.px(16)
		d.placeButton(d.detailToggle, pad, y, width, d.px(28))
		y += toggleHeight
	}
	if d.expanded {
		h := detailsHeight
		moveWindow.Call(d.details, uintptr(pad), uintptr(y), uintptr(contentWidth), uintptr(h), 1)
		showWindow.Call(d.details, 1)
		y += h + gap
	} else {
		showWindow.Call(d.details, 0)
	}
	if d.footer != "" {
		h := d.footerControl()
		moveWindow.Call(h, uintptr(pad), uintptr(y), uintptr(contentWidth), uintptr(footerHeight), 1)
		y += footerHeight + gap
	}
	d.action = rect{Top: int32(y), Right: int32(width), Bottom: int32(y + actionHeight)}
	buttons := append([]uintptr{}, d.buttons...)
	if permissionNeedsDismissButton(d.prompt, d.consentPair, d.result) {
		buttons = append(buttons, d.cancelButton())
	}
	if d.answered != nil && len(buttons) == 1 && len(positions) > 0 {
		// A content dialog's one button stands in the right half of the
		// row, as WinUI's ContentDialog places a lone Close button.
		half := (contentWidth - d.px(8)) / 2
		positions[0].Left, positions[0].Right = int32(contentWidth-half), int32(contentWidth)
	}
	for i, h := range buttons {
		r := positions[i]
		d.placeButton(h, pad+int(r.Left), y+pad+int(r.Top), int(r.Right-r.Left), int(r.Bottom-r.Top))
	}
	height := y + actionHeight
	x, top := int(work.Left)+(int(work.Right-work.Left)-width-frameW)/2, int(work.Top)+(int(work.Bottom-work.Top)-height-frameH)/2
	if suggested != nil {
		x, top = int(suggested.Left), int(suggested.Top)
	} else if d.start != (time.Time{}) {
		x, top = int(outer.Left), int(outer.Top)
	}
	x = max(int(work.Left), min(x, int(work.Right)-width-frameW))
	top = max(int(work.Top), min(top, int(work.Bottom)-height-frameH))
	setWindowPos.Call(d.hwnd, 0, uintptr(x), uintptr(top), uintptr(width+frameW), uintptr(height+frameH), 0x0004|0x0010)
	d.orderControls()
	invalidateRect.Call(d.hwnd, 0, 1)
}

func permissionVisibleFooter(prompt QuestionPrompt, result bool) string {
	if !result && prompt.Permission && prompt.PermissionView != nil && prompt.PermissionView.Warning != nil {
		return *prompt.PermissionView.Warning
	}
	return prompt.Footer
}

// permissionNeedsDismissButton: a separate Cancel only where no button
// already declines. A result has its one acknowledgement, a prompt with a
// Dismiss choice answers it on Escape and the close box, and a consent pair
// or a pairing prompt carries its own decline.
func permissionNeedsDismissButton(prompt QuestionPrompt, consentPair, result bool) bool {
	return !result && prompt.Dismiss == "" && !consentPair && !(prompt.PairingPrompt && prompt.Permission && !prompt.AppChoice)
}

func permissionReservedHeight(actions, footer, toggle, gap int) int {
	reserved := actions + toggle
	if footer > 0 {
		reserved += footer + gap
	}
	return reserved
}

// Include every expanded region before deciding whether the minimum scrolling
// body and all action rows fit. A viewport fallback preserves all choices.
func permissionTextBudget(maxHeight, reserved, pad, gap, detailsHeight, minimumBody int) (int, bool) {
	body := maxHeight - reserved - pad
	if detailsHeight > 0 {
		body -= detailsHeight + gap
	}
	return body, body >= minimumBody
}

// permissionEqualWidths gives every button of a row of two or more the same
// width, filling width with gap between them, when every label with its
// padding fits that width. Otherwise it returns widths unchanged. The last
// button takes the pixels the division leaves.
func permissionEqualWidths(widths, labels []int, width, gap, padding int) []int {
	n := len(widths)
	if n < 2 || len(labels) != n {
		return widths
	}
	each := (width - (n-1)*gap) / n
	for _, label := range labels {
		if label+padding > each {
			return widths
		}
	}
	equal := make([]int, n)
	for i := range equal {
		equal[i] = each
	}
	equal[n-1] = width - (n-1)*(each+gap)
	return equal
}

// permissionFocusMargin is the room around a drawn button that holds its
// keyboard focus mark: 2 px in the text colour and 1 px in the background's.
const permissionFocusMargin = 3

// placeButton moves a drawn button so its visible face covers x, y, w, h; the
// window around it is larger by the focus mark's room. High contrast draws
// native buttons, which take exactly the face.
func (d *permissionDialog) placeButton(h uintptr, x, y, w, height int) {
	if h == 0 {
		return
	}
	m := 0
	if !d.contrast {
		m = d.px(permissionFocusMargin)
	}
	moveWindow.Call(h, uintptr(x-m), uintptr(y-m), uintptr(w+2*m), uintptr(height+2*m), 1)
}

// Native buttons keep their HWND, names, tab order, keyboard and default
// behavior; this layout only assigns rows and pixel bounds.
func permissionButtonLayout(widths []int, width, gap, height int) ([]rect, int) {
	positions := make([]rect, len(widths))
	x, y := 0, 0
	for i, desired := range widths {
		w := min(width, desired)
		if x > 0 && x+w > width {
			x = 0
			y += height + gap
		}
		positions[i] = rect{int32(x), int32(y), int32(x + w), int32(y + height)}
		x += w + gap
	}
	return positions, y + height
}

func (d *permissionDialog) measureWidth(text string) int {
	dc, _, _ := permissionGetDC.Call(d.hwnd)
	defer permissionReleaseDC.Call(d.hwnd, dc)
	old, _, _ := permissionSelectObject.Call(dc, d.fonts[0])
	defer permissionSelectObject.Call(dc, old)
	r := rect{}
	u, _ := syscall.UTF16FromString(text)
	permissionDrawText.Call(dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&r)), 0x0020|0x0800|permissionDrawCalc)
	return int(r.Right)
}

var permissionGetItem = user32.NewProc("GetDlgItem")

func (d *permissionDialog) item(id int) uintptr {
	h, _, _ := permissionGetItem.Call(d.hwnd, uintptr(id))
	return h
}
func (d *permissionDialog) cancelButton() uintptr    { return d.item(idcCancel) }
func (d *permissionDialog) overflowControl() uintptr { return d.item(permissionOverflowID) }
func (d *permissionDialog) ensureOverflow(text string) uintptr {
	h := d.overflowControl()
	if h == 0 {
		name := "Request"
		if v := d.prompt.PermissionView; v != nil && v.Question != "" {
			name = v.Question
		} else if d.prompt.Instruction != "" {
			name = d.prompt.Instruction
		}
		if _, err := d.label(name, permissionOverflowLabel); err != nil {
			d.err = err
			//unchecked: d.err already carries the failure; EndDialog fails only on a window that is already gone
			permissionEndDialog.Call(d.hwnd, ^uintptr(0))
			return 0
		}
		var err error
		h, err = d.control("EDIT", text, wsTabStop|0x0004|0x0040|0x0800|0x00200000, permissionOverflowID)
		if err != nil {
			d.err = err
			permissionEndDialog.Call(d.hwnd, ^uintptr(0))
			return 0
		}
	}
	setWindowText.Call(h, uintptr(unsafe.Pointer(utf16(editText(text)))))
	return h
}
func (d *permissionDialog) footerControl() uintptr {
	h := d.item(permissionFooterID)
	if h == 0 {
		var err error
		h, err = d.control("STATIC", d.footer, 0x0080, permissionFooterID)
		if err != nil {
			d.err = err
			permissionEndDialog.Call(d.hwnd, ^uintptr(0))
		}
	}
	return h
}

func (d *permissionDialog) palette() {
	for _, h := range []uintptr{d.background, d.cardBrush} {
		if h != 0 {
			permissionDeleteObject.Call(h)
		}
	}
	d.contrast = permissionHighContrast()
	d.dark = permissionDarkMode()
	d.colors = permissionThemeColors(d.dark, d.prompt.Level)
	if d.contrast {
		color := func(index int) uint32 { c, _, _ := permissionGetSysColor.Call(uintptr(index)); return uint32(c) }
		d.colors.background, d.colors.header, d.colors.text, d.colors.headerText = color(5), color(5), color(8), color(8)
		d.colors.border = color(6)
	}
	d.bgColor, d.cardColor, d.ink, d.border = d.colors.background, d.colors.header, d.colors.text, d.colors.border
	d.background, _, _ = createSolidBrush.Call(uintptr(d.bgColor))
	d.cardBrush, _, _ = createSolidBrush.Call(uintptr(d.cardColor))
}

// permissionFrameAttribute sets one DWM window attribute; a test replaces it
// to record the values. Windows before 11 build 22000 rejects the caption,
// text, border and corner attributes with E_INVALIDARG, which leaves the
// standard frame and is ignored.
var permissionFrameAttribute = func(hwnd uintptr, attribute, value uint32) {
	if dwmSetWindowAttribute.Find() == nil {
		dwmSetWindowAttribute.Call(hwnd, uintptr(attribute), uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value)) //unchecked: unsupported attributes keep the standard frame
	}
}

// permissionFrameAttributes paints the title bar and border in the header
// band's colour, with the header text colour on the caption, and keeps square
// corners. High contrast keeps the system caption colours.
func permissionFrameAttributes(colors permissionColors, dark, contrast bool) [][2]uint32 {
	mode := uint32(0)
	if dark && !contrast {
		mode = 1
	}
	attributes := [][2]uint32{{dwmUseImmersiveDarkMode, mode}, {dwmWindowCornerPreference, dwmCornerDoNotRound}}
	if !contrast {
		attributes = append(attributes, [2]uint32{dwmCaptionColor, colors.header},
			[2]uint32{dwmTextColor, colors.headerText}, [2]uint32{dwmBorderColor, colors.header})
	}
	return attributes
}

func (d *permissionDialog) frameTheme() {
	applyFrameAttributes(d.hwnd, d.colors, d.dark, d.contrast)
}

func applyFrameAttributes(hwnd uintptr, colors permissionColors, dark, contrast bool) {
	for _, a := range permissionFrameAttributes(colors, dark, contrast) {
		permissionFrameAttribute(hwnd, a[0], a[1])
	}
}

// popupFrameTheme gives another popup window, such as a TaskDialog, the
// permission dialog's frame for the level: the same colour source and the
// same high-contrast rule.
func popupFrameTheme(hwnd uintptr, level PromptLevel) {
	dark := permissionDarkMode()
	applyFrameAttributes(hwnd, permissionThemeColors(dark, level), dark, permissionHighContrast())
}

// permissionHighContrast reports the system high-contrast setting; a test
// replaces it. A failed query counts as high contrast.
var permissionHighContrast = func() bool {
	contrast := highContrast{Size: uint32(unsafe.Sizeof(highContrast{}))}
	ok, _, _ := systemParameters.Call(spiGetHighContrast, uintptr(contrast.Size), uintptr(unsafe.Pointer(&contrast)), 0)
	return ok == 0 || contrast.Flags&hcfHighContrastOn != 0
}

func (d *permissionDialog) paint(dc uintptr) {
	var r rect
	getClientRect.Call(d.hwnd, uintptr(unsafe.Pointer(&r)))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), d.background)
	if d.card.Bottom > d.card.Top {
		fillRect.Call(dc, uintptr(unsafe.Pointer(&d.card)), d.cardBrush)
	}
	if !d.contrast && d.action.Bottom > d.action.Top {
		area, line := d.action, d.action
		area.Bottom = r.Bottom
		line.Bottom = line.Top + int32(max(1, d.px(1)))
		d.fill(dc, area, d.colors.area)
		d.fill(dc, line, d.colors.line)
	}
	if !d.overflow && d.requesterIcon != 0 && d.iconBounds.Bottom > d.iconBounds.Top {
		r := d.iconBounds
		permissionDrawIcon.Call(dc, uintptr(r.Left), uintptr(r.Top), d.requesterIcon, uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0, 0, 3) // DI_NORMAL
	}
}

func (d *permissionDialog) fill(dc uintptr, r rect, color uint32) {
	brush, _, _ := createSolidBrush.Call(uintptr(color))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
	permissionDeleteObject.Call(brush)
}

func (d *permissionDialog) isButton(h uintptr) bool {
	if h == d.cancelButton() || h == d.detailToggle || (d.credential != nil && h == d.credential.getKey && h != 0) {
		return true
	}
	for _, b := range d.buttons {
		if h == b {
			return true
		}
	}
	return false
}

// paintButton draws a button's face inside its focus room: a standard
// button with a 1 px edge whose top or bottom side is its own colour, the
// default answer in the accent colour with no edge, and Show details as text.
// Corners are 4 px and smooth over the colour behind the button. The focus
// mark shows only while the person uses the keyboard.
func (d *permissionDialog) paintButton(draw *permissionCustomDraw) {
	c := d.colors
	fill, ink := c.button, d.ink
	top, side, bottom := c.edgeTop, c.edge, c.edgeBottom
	link := draw.Header.From == d.detailToggle
	behind := d.bgColor
	var area rect
	getWindowRect.Call(draw.Header.From, uintptr(unsafe.Pointer(&area)))
	origin := struct{ X, Y int32 }{area.Left, area.Top}
	permissionScreenToClient.Call(d.hwnd, uintptr(unsafe.Pointer(&origin)))
	if d.action.Bottom > d.action.Top && origin.Y >= d.action.Top {
		behind = c.area
	}
	enabled, _, _ := permissionIsEnabled.Call(draw.Header.From)
	state, _, _ := sendMessage.Call(draw.Header.From, permissionButtonGetState, 0, 0)
	hot, down := draw.State&0x40 != 0, state&4 != 0
	switch {
	case down:
		fill = c.pressed
	case hot:
		fill = c.hover
	}
	defaultID, _, _ := sendMessage.Call(d.hwnd, permissionDMGetDefID, 0, 0)
	switch {
	case enabled == 0:
		fill, ink = c.disabled, c.disabledText
		top, bottom = side, side
	case (defaultID & 0xffff) == draw.Header.ID:
		fill, ink = c.accent, c.accentText
		if down {
			fill = c.accentPressed
		} else if hot {
			fill = c.accentHover
		}
		top, side, bottom = fill, fill, fill
	}
	d.fill(draw.DC, draw.Bounds, behind)
	m := int32(d.px(permissionFocusMargin))
	face := draw.Bounds
	face.Left += m
	face.Top += m
	face.Right -= m
	face.Bottom -= m
	if link {
		ink = c.link
	} else {
		d.face(draw.DC, face, fill, top, side, bottom, behind)
	}
	old, _, _ := permissionSelectObject.Call(draw.DC, d.fonts[0])
	defer permissionSelectObject.Call(draw.DC, old)
	setTextColor.Call(draw.DC, uintptr(ink))
	permissionBkMode.Call(draw.DC, 1)
	length, _, _ := getWindowTextLength.Call(draw.Header.From)
	text := make([]uint16, length+1)
	getWindowText.Call(draw.Header.From, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
	r := face
	r.Left += int32(d.px(8))
	r.Right -= int32(d.px(8))
	format := uintptr(0x0001 | 0x0004 | 0x0020 | 0x0800)
	if link {
		format &^= 0x0001 // Keep native Button identity; draw its compact label left-aligned.
	}
	permissionDrawText.Call(draw.DC, uintptr(unsafe.Pointer(&text[0])), length, uintptr(unsafe.Pointer(&r)), format)
	cues, _, _ := sendMessage.Call(draw.Header.From, permissionWMQueryUIState, 0, 0)
	if focus, _, _ := permissionGetFocus.Call(); focus == draw.Header.From && cues&permissionUISFHideFocus == 0 {
		outer := int32(max(2, d.px(2)))
		ring := draw.Bounds
		d.frame(draw.DC, ring, outer, d.ink)
		ring.Left += outer
		ring.Top += outer
		ring.Right -= outer
		ring.Bottom -= outer
		d.frame(draw.DC, ring, int32(max(1, d.px(1))), behind)
	}
}

const (
	permissionWMQueryUIState = 0x0129
	permissionUISFHideFocus  = 0x1
)

var permissionScreenToClient = user32.NewProc("ScreenToClient")

// frame draws a rectangle's outline of thickness t.
func (d *permissionDialog) frame(dc uintptr, r rect, t int32, color uint32) {
	for _, side := range []rect{
		{r.Left, r.Top, r.Right, r.Top + t}, {r.Left, r.Bottom - t, r.Right, r.Bottom},
		{r.Left, r.Top, r.Left + t, r.Bottom}, {r.Right - t, r.Top, r.Right, r.Bottom},
	} {
		d.fill(dc, side, color)
	}
}

// face draws a button face with 4 px corners. Each corner pixel mixes the
// colour behind, the edge and the fill by how much of it the rounded outline
// covers, sampled 8 by 8.
func (d *permissionDialog) face(dc uintptr, r rect, fill, top, side, bottom, behind uint32) {
	t := int32(max(1, d.px(1)))
	d.fill(dc, r, fill)
	d.fill(dc, rect{r.Left, r.Top, r.Left + t, r.Bottom}, side)
	d.fill(dc, rect{r.Right - t, r.Top, r.Right, r.Bottom}, side)
	d.fill(dc, rect{r.Left, r.Top, r.Right, r.Top + t}, top)
	d.fill(dc, rect{r.Left, r.Bottom - t, r.Right, r.Bottom}, bottom)
	radius := d.px(4)
	w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
	if w < 2*radius || h < 2*radius {
		return
	}
	outer, inner := float64(radius*radius), float64((radius-int(t))*(radius-int(t)))
	for y := 0; y < radius; y++ {
		for x := 0; x < radius; x++ {
			var out, rim int
			for i := 0; i < 64; i++ {
				dx := float64(radius) - float64(x) - (float64(i%8)+0.5)/8
				dy := float64(radius) - float64(y) - (float64(i/8)+0.5)/8
				switch q := dx*dx + dy*dy; {
				case q > outer:
					out++
				case q > inner:
					rim++
				}
			}
			for k := 0; k < 4; k++ {
				px, py, edge := x, y, top
				if k&1 != 0 {
					px = w - 1 - x
				}
				if k&2 != 0 {
					py, edge = h-1-y, bottom
				}
				c := permissionMix(behind, edge, fill, out, rim)
				permissionSetPixel.Call(dc, uintptr(int(r.Left)+px), uintptr(int(r.Top)+py), uintptr(c))
			}
		}
	}
}

var permissionSetPixel = gdi32.NewProc("SetPixelV")

// permissionMix weighs three colours by out, rim and the rest of 64 samples.
func permissionMix(behind, edge, fill uint32, out, rim int) uint32 {
	var c uint32
	for shift := 0; shift < 24; shift += 8 {
		ch := func(v uint32) int { return int(v >> shift & 255) }
		c |= uint32((ch(behind)*out+ch(edge)*rim+ch(fill)*(64-out-rim)+32)/64) << shift
	}
	return c
}

func (d *permissionDialog) freeResources() {
	d.freeRequesterIcon()
	for _, h := range append(d.fonts, d.background, d.cardBrush) {
		if h != 0 {
			permissionDeleteObject.Call(h)
		}
	}
	d.fonts = nil
	d.background = 0
	d.cardBrush = 0
}
