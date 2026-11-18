package win

import (
	"fmt"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")

	registerClass     = user32.NewProc("RegisterClassExW")
	createWindow      = user32.NewProc("CreateWindowExW")
	destroyWindowProc = user32.NewProc("DestroyWindow")
	fillRect          = user32.NewProc("FillRect")
	invalidateRect    = user32.NewProc("InvalidateRect")
	// setWindowLong is SetWindowLongPtrW; 32-bit Windows exports the
	// pointer-sized form only as SetWindowLongW.
	setWindowLong       = user32.NewProc(setWindowLongName())
	defWindowProc       = user32.NewProc("DefWindowProcW")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	isDialogMessage     = user32.NewProc("IsDialogMessageW")
	postQuit            = user32.NewProc("PostQuitMessage")
	postMessage         = user32.NewProc("PostMessageW")
	sendMessage         = user32.NewProc("SendMessageW")
	showWindow          = user32.NewProc("ShowWindow")
	isWindowVisible     = user32.NewProc("IsWindowVisible")
	isIconic            = user32.NewProc("IsIconic")
	moveWindow          = user32.NewProc("MoveWindow")
	getClientRect       = user32.NewProc("GetClientRect")
	getWindowRect       = user32.NewProc("GetWindowRect")
	loadCursor          = user32.NewProc("LoadCursorW")
	loadIcon            = user32.NewProc("LoadIconW")
	loadImage           = user32.NewProc("LoadImageW")
	setWindowText       = user32.NewProc("SetWindowTextW")
	getWindowText       = user32.NewProc("GetWindowTextW")
	getWindowTextLength = user32.NewProc("GetWindowTextLengthW")
	setFocus            = user32.NewProc("SetFocus")
	dpiAware            = user32.NewProc("SetProcessDPIAware")
	dpiAwareness        = user32.NewProc("SetProcessDpiAwarenessContext")
	dpiForWindow        = user32.NewProc("GetDpiForWindow")
	systemParameters    = user32.NewProc("SystemParametersInfoW")

	dwmapi                = windows.NewLazySystemDLL("dwmapi.dll")
	dwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")

	createSolidBrush = gdi32.NewProc("CreateSolidBrush")
	createFont       = gdi32.NewProc("CreateFontW")
	setBkColor       = gdi32.NewProc("SetBkColor")
	setTextColor     = gdi32.NewProc("SetTextColor")

	getModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	getConsoleWindow = kernel32.NewProc("GetConsoleWindow")
)

func setWindowLongName() string {
	if unsafe.Sizeof(uintptr(0)) == 4 {
		return "SetWindowLongW"
	}
	return "SetWindowLongPtrW"
}

const (
	wsOverlappedWindow = 0x00CF0000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	wsBorder           = 0x00800000
	wsExControlParent  = 0x00010000
	cwUseDefault       = 0x80000000

	wmDestroy        = 0x0002
	wmSize           = 0x0005
	wmSettingChange  = 0x001A
	wmGetMinMaxInfo  = 0x0024
	wmSetFont        = 0x0030
	wmSetText        = 0x000C
	wmCommand        = 0x0111
	wmCtlColorEdit   = 0x0133
	wmCtlColorStatic = 0x0138
	wmThemeChanged   = 0x031A
	wmApp            = 0x8000
	wmQueued         = wmApp + 1

	swShowNormal = 1
	redraw       = 1

	idcArrow       = 32512
	idiApplication = 32512

	// appIconResource is the resource id monitor/panel.rc packs panel.ico
	// under (CREATEPROCESS_MANIFEST_RESOURCE_ID's icon counterpart — by
	// convention, and the id this file's own writeRC in
	// monitor/icon/gen/main.go uses, id 1). imageIcon and lrDefaultColor
	// are LoadImageW's IMAGE_ICON and LR_DEFAULTCOLOR.
	appIconResource = 1
	imageIcon       = 1
	lrDefaultColor  = 0x00000000

	defaultCharSet   = 1
	clearTypeQuality = 5

	esAutoHScroll = 0x0080

	inkText = 0x00202020
	paper   = 0x00FFFFFF
)

const (
	// DPI_AWARENESS_CONTEXT_SYSTEM_AWARE, which the header spells as the
	// pointer-shaped constant -2.
	dpiContextSystemAware = ^uintptr(1)

	// Documented DWM window attributes. The backdrop is supported from
	// Windows 11 build 22621; corners and dark captions from build 22000.
	// Older Windows versions reject these optional attributes.
	// https://learn.microsoft.com/windows/win32/api/dwmapi/ne-dwmapi-dwmwindowattribute
	dwmUseImmersiveDarkMode   = 20
	dwmWindowCornerPreference = 33
	dwmSystemBackdropType     = 38
	dwmCornerRound            = 2
	dwmCornerDoNotRound       = 1
	dwmBorderColor            = 34
	dwmCaptionColor           = 35
	dwmTextColor              = 36
	dwmBackdropNone           = 1
	dwmBackdropMainWindow     = 2

	spiGetHighContrast = 0x0042
	hcfHighContrastOn  = 0x0001
)

// The structs below are the C structs the calls above take. Their field
// order and types are transcribed from the Windows headers and checked against
// them, on both the 32- and 64-bit layouts, by layout_windows_test.go. Go's own
// alignment reproduces the Microsoft layout exactly, so none of them carries
// hand-written padding — adding some breaks the 32-bit build silently, which is
// what the test exists to catch.

type wndClassEx struct {
	Size, Style                   uint32
	WndProc                       uintptr
	ClsExtra, WndExtra            int32
	Instance, Icon, Cursor, Brush syscall.Handle
	MenuName, ClassName           *uint16
	IconSm                        syscall.Handle
}

type message struct {
	Hwnd   syscall.Handle
	Msg    uint32
	WParam uintptr
	LParam uintptr
	Time   uint32
	X, Y   int32
}

type rect struct{ Left, Top, Right, Bottom int32 }
type point struct{ X, Y int32 }
type minMaxInfo struct {
	Reserved, MaxSize, MaxPosition, MinTrack, MaxTrack point
}
type highContrast struct {
	Size, Flags   uint32
	DefaultScheme *uint16
}

var (
	live   sync.Mutex
	byHwnd = map[syscall.Handle]*Window{}
	proc   = syscall.NewCallback(dispatch)

	sharedPanel = sync.OnceValues(register)
)

// panel is what every window of ours is made from, and all of it is
// process-wide: a window class may be registered only once, the dpi mode may be
// chosen only before the first window exists, and one background brush serves
// every window that asks.
type panel struct {
	class    *uint16
	brush    syscall.Handle
	instance uintptr
}

func register() (panel, error) {
	makeDPIAware()

	inst, _, _ := getModuleHandle.Call(0)        //unchecked: GetModuleHandle(NULL) is the running image and cannot fail
	cursor, _, _ := loadCursor.Call(0, idcArrow) //unchecked: a stock cursor; a zero handle only means the class registers without one
	iconLarge := loadAppIcon(inst, 32)
	iconSmall := loadAppIcon(inst, 16)
	brush, _, _ := createSolidBrush.Call(paper)
	p := panel{class: utf16("abstraction.panel"), brush: syscall.Handle(brush), instance: inst}

	wc := wndClassEx{
		Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: proc,
		Instance: syscall.Handle(inst), Icon: syscall.Handle(iconLarge),
		Cursor: syscall.Handle(cursor), Brush: p.brush, ClassName: p.class,
		IconSm: syscall.Handle(iconSmall),
	}
	if r, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return panel{}, fmt.Errorf("register window class: %w", err)
	}
	return p, nil
}

// loadAppIcon loads the size by size square icon packed into the running
// executable at resource id 1 by monitor/panel.rc (monitor/icon/gen/main.go
// writes both the .rc and the panel.ico it points at). inst is the module
// handle LoadImageW resolves that resource against; passing 0 for it, as a
// plain `go build` without the generated monitor/internal/panelres/rsrc_windows_*.syso files
// does implicitly by finding no resource at all, falls back to the stock
// IDI_APPLICATION icon so the window and tray still draw something.
func loadAppIcon(inst uintptr, size int32) syscall.Handle {
	h, _, _ := loadImage.Call(inst, appIconResource, imageIcon, uintptr(size), uintptr(size), lrDefaultColor)
	if h == 0 {
		h, _, _ = loadIcon.Call(0, idiApplication)
	}
	return syscall.Handle(h)
}

func makeDPIAware() {
	if dpiAwareness.Find() == nil {
		if ok, _, _ := dpiAwareness.Call(dpiContextSystemAware); ok != 0 {
			return
		}
	}
	dpiAware.Call()
}

// Window is one top-level window and everything drawn in it.
type Window struct {
	h           syscall.Handle
	instance    uintptr
	dpi         int
	minWidth    int
	minHeight   int
	body        syscall.Handle
	brush       syscall.Handle
	modernFrame bool

	next  int32
	click map[int32]func()
	tint  map[syscall.Handle]uint32
	size  func(w, h int)

	// sessionChange receives lock and unlock broadcasts registered through
	// WatchSessionChanges. The presenter uses it to close an open permission dialog
	// when Windows moves away from the interactive desktop.
	sessionChange func(locked bool)
	// desktopHooks are the WatchDesktopSwitch hooks, ended on destroy.
	desktopHooks []uintptr

	// copyData answers a WM_COPYDATA on the UI thread; nil ignores it.
	copyData func(kind uintptr, data []byte) bool

	// closing answers the person's close (WM_CLOSE) on the UI thread; true
	// keeps the window. nil closes it.
	closing func() bool

	mu     sync.Mutex
	queued []func()
}

// Run opens the window, hands it to build, and pumps its messages until it
// closes. Size is given at 96 dpi and scaled to this machine's.
//
// The window, its controls and its message loop all live on one OS thread —
// Windows gives a handle to the thread that created it and GetMessage only ever
// sees that thread's queue. Holding the whole life of the window inside a single
// locked call is what makes that true without anyone having to remember it, so
// there is no way to open a window here and pump it somewhere else.
//
// Work that must not block the window goes to Do.
func Run(title string, width, height int, build func(*Window)) error {
	return run(title, width, height, 0, 0, true, build)
}

// RunWithMinimum keeps at least minWidth by minHeight client units available
// while the user resizes the window. All dimensions are in 96-dpi units.
func RunWithMinimum(title string, width, height, minWidth, minHeight int, build func(*Window)) error {
	return run(title, width, height, minWidth, minHeight, true, build)
}

// RunHidden pumps a window's messages the same way Run does, but never shows
// it. It receives queued work and session-lock messages without a visible
// surface of its own. Close ends it, since it has no title
// bar for a person to close.
func RunHidden(title string, build func(*Window)) error {
	return run(title, 0, 0, 0, 0, false, build)
}

func run(title string, width, height, minWidth, minHeight int, visible bool, build func(*Window)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	w, err := open(title, width, height, minWidth, minHeight)
	if err != nil {
		return err
	}
	defer forget(w.h)

	build(w)
	w.pump(visible)
	return nil
}

func open(title string, width, height, minWidth, minHeight int) (*Window, error) {
	p, err := sharedPanel()
	if err != nil {
		return nil, err
	}

	hwnd, _, err := createWindow.Call(wsExControlParent,
		uintptr(unsafe.Pointer(p.class)), uintptr(unsafe.Pointer(utf16(title))),
		wsOverlappedWindow, cwUseDefault, cwUseDefault, uintptr(width), uintptr(height),
		0, 0, p.instance, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("create window: %w", err)
	}

	w := &Window{h: syscall.Handle(hwnd), instance: p.instance, dpi: 96,
		minWidth: minWidth, minHeight: minHeight, brush: p.brush,
		click: map[int32]func(){}, tint: map[syscall.Handle]uint32{}, next: 100}
	live.Lock()
	byHwnd[w.h] = w
	live.Unlock()

	// The window's own dpi, not the system's. A process Windows refused to make
	// dpi-aware is handed a 96-dpi coordinate space and the picture is stretched
	// for it afterwards; asking the system instead would scale the layout a
	// second time, inside a space that was never enlarged. This machine draws
	// that exactly: a 150% display, a layout 1.5x too big, and a window still
	// 800 units wide.
	if dpiForWindow.Find() == nil {
		if d, _, _ := dpiForWindow.Call(hwnd); d >= 96 {
			w.dpi = int(d)
		}
	}
	w.body = w.font(9, 400)
	w.client(width, height)
	return w, nil
}

func forget(h syscall.Handle) {
	live.Lock()
	delete(byHwnd, h)
	live.Unlock()
}

func (w *Window) pump(visible bool) {
	if visible {
		showWindow.Call(uintptr(w.h), swShowNormal)
	}
	if w.size != nil {
		w.resized()
	}
	var m message
	for {
		r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		if ok, _, _ := isDialogMessage.Call(uintptr(w.h), uintptr(unsafe.Pointer(&m))); ok != 0 {
			continue
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// client sizes the window so its client area is w by h at this machine's dpi.
func (w *Window) client(cw, ch int) {
	var outer, inner rect
	getWindowRect.Call(uintptr(w.h), uintptr(unsafe.Pointer(&outer)))
	getClientRect.Call(uintptr(w.h), uintptr(unsafe.Pointer(&inner)))
	frame := int(outer.Right-outer.Left) - int(inner.Right)
	title := int(outer.Bottom-outer.Top) - int(inner.Bottom)
	moveWindow.Call(uintptr(w.h), uintptr(outer.Left), uintptr(outer.Top),
		uintptr(w.px(cw)+frame), uintptr(w.px(ch)+title), redraw)
}

func (w *Window) font(pt, weight int) syscall.Handle {
	const (
		autoWidth, noEscapement, noOrientation      = 0, 0, 0
		upright, notUnderlined, notStruckOut        = 0, 0, 0
		defaultPrecision, defaultClipping, anyPitch = 0, 0, 0
	)
	// A negative height asks for that character height; the same number
	// positive is the cell height, which draws visibly larger.
	height := -(pt * w.dpi) / 72
	h, _, _ := createFont.Call(
		uintptr(height), autoWidth, noEscapement, noOrientation, uintptr(weight),
		upright, notUnderlined, notStruckOut,
		defaultCharSet, defaultPrecision, defaultClipping, clearTypeQuality, anyPitch,
		uintptr(unsafe.Pointer(utf16("Segoe UI"))))
	return syscall.Handle(h)
}

func (w *Window) px(n int) int { return n * w.dpi / 96 }

// useModernFrame lets Windows render the WebView2 host's standard caption,
// corners and backdrop. The WebView owns its client pixels; native caption
// controls, hit testing and sizing remain with DefWindowProc.
func (w *Window) useModernFrame() {
	w.modernFrame = true
	w.refreshFrame()
}

func (w *Window) refreshFrame() {
	if !w.modernFrame || dwmSetWindowAttribute.Find() != nil {
		return
	}
	contrast := highContrast{Size: uint32(unsafe.Sizeof(highContrast{}))}
	if ok, _, _ := systemParameters.Call(spiGetHighContrast, uintptr(contrast.Size), uintptr(unsafe.Pointer(&contrast)), 0); ok == 0 { //unchecked: SystemParametersInfo's BOOL is checked; leave the system frame when the accessibility setting cannot be read
		return
	}
	dark, backdrop := uint32(0), uint32(dwmBackdropNone)
	if contrast.Flags&hcfHighContrastOn == 0 {
		backdrop = dwmBackdropMainWindow
		if appDarkMode() {
			dark = 1
		}
	}
	w.setFrameAttribute(dwmUseImmersiveDarkMode, dark)
	w.setFrameAttribute(dwmWindowCornerPreference, dwmCornerRound)
	w.setFrameAttribute(dwmSystemBackdropType, backdrop)
}

func (w *Window) setFrameAttribute(attribute, value uint32) {
	hr, _, _ := dwmSetWindowAttribute.Call(uintptr(w.h), uintptr(attribute), uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value)) //unchecked: DWM returns HRESULT; unsupported attributes preserve Windows' standard frame
	if int32(hr) < 0 {
		return
	}
}

// appDarkMode reads the same per-user app theme WebView2 follows. A missing
// preference keeps Windows' default light caption. Settings changes arrive
// through the window's normal WM_SETTINGCHANGE / WM_THEMECHANGED messages.
func appDarkMode() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	light, _, err := key.GetIntegerValue("AppsUseLightTheme")
	closeErr := key.Close()
	return err == nil && closeErr == nil && light == 0
}

// minimumOuterSize converts a logical client minimum to Win32's physical
// outer-window tracking size. The current frame measurement includes the
// title bar and resize borders that WM_GETMINMAXINFO expects.
func minimumOuterSize(minWidth, minHeight, dpi int, outer, client rect) point {
	frameWidth := int(outer.Right-outer.Left) - int(client.Right-client.Left)
	frameHeight := int(outer.Bottom-outer.Top) - int(client.Bottom-client.Top)
	return point{
		X: int32((minWidth*dpi+95)/96 + frameWidth),
		Y: int32((minHeight*dpi+95)/96 + frameHeight),
	}
}

func (w *Window) setMinimumTrackSize(lparam uintptr) bool {
	if lparam == 0 || w.minWidth <= 0 || w.minHeight <= 0 {
		return false
	}
	var outer, client rect
	if ok, _, _ := getWindowRect.Call(uintptr(w.h), uintptr(unsafe.Pointer(&outer))); ok == 0 { //unchecked: GetWindowRect's BOOL is checked; last error adds no recovery to this optional size constraint
		return false
	}
	if ok, _, _ := getClientRect.Call(uintptr(w.h), uintptr(unsafe.Pointer(&client))); ok == 0 { //unchecked: GetClientRect's BOOL is checked; last error adds no recovery to this optional size constraint
		return false
	}
	minimum := minimumOuterSize(w.minWidth, w.minHeight, w.dpi, outer, client)
	info := (*minMaxInfo)(nativePointer(lparam))
	info.MinTrack.X = max(info.MinTrack.X, minimum.X)
	info.MinTrack.Y = max(info.MinTrack.Y, minimum.Y)
	return true
}

// Do runs f on the thread that owns the window. Every control here is touched
// from that thread only: a handle is owned by the thread that created it, and
// the work behind these buttons reaches a NAS and takes seconds.
func (w *Window) Do(f func()) {
	w.mu.Lock()
	w.queued = append(w.queued, f)
	w.mu.Unlock()
	postMessage.Call(uintptr(w.h), wmQueued, 0, 0)
}

// OnSize lays the controls out. Called once at startup and on every resize,
// with the client area in 96-dpi units.
func (w *Window) OnSize(f func(width, height int)) { w.size = f }

// Handle is the window's handle, the owner of the prompts it shows; another
// window owned by it, such as the platform's administrator prompt, opens in
// front of it.
func (w *Window) Handle() uintptr { return uintptr(w.h) }

// Close destroys the window, ending Run's or RunHidden's message pump. A
// hidden window built with RunHidden has no title bar close button, so this
// is how code such as a tray icon's Quit item ends it.
func (w *Window) Close() { destroyWindowProc.Call(uintptr(w.h)) } //unchecked: Call's error is the raw GetLastError, not meaningful without a failed primary return; DestroyWindow's failure here has no recovery

func (w *Window) resized() {
	var r rect
	getClientRect.Call(uintptr(w.h), uintptr(unsafe.Pointer(&r)))
	w.size(int(r.Right)*96/w.dpi, int(r.Bottom)*96/w.dpi)
}

func (w *Window) child(class string, style, exStyle uintptr, text string) *Control {
	w.next++
	h, _, _ := createWindow.Call(exStyle,
		uintptr(unsafe.Pointer(utf16(class))), uintptr(unsafe.Pointer(utf16(text))),
		wsChild|wsVisible|style, 0, 0, 0, 0, uintptr(w.h), uintptr(w.next), w.instance, 0)
	c := &Control{h: syscall.Handle(h), w: w, id: w.next, shown: text}
	sendMessage.Call(h, wmSetFont, uintptr(w.body), redraw)
	return c
}

// Control is anything drawn in the window.
type Control struct {
	h     syscall.Handle
	w     *Window
	id    int32
	shown string
}

// Place positions the control in 96-dpi units.
func (c *Control) Place(x, y, w, h int) {
	moveWindow.Call(uintptr(c.h), uintptr(c.w.px(x)), uintptr(c.w.px(y)),
		uintptr(c.w.px(w)), uintptr(c.w.px(h)), redraw)
}

// SetText writes the control's text, and skips the write when it has not
// changed: this window redraws every second and a control rewritten with what it
// already says still flickers and still loses a selection.
func (c *Control) SetText(s string) {
	if c.shown == s {
		return
	}
	c.shown = s
	sendMessage.Call(uintptr(c.h), wmSetText, 0, uintptr(unsafe.Pointer(utf16(s))))
}

func (c *Control) Text() string {
	n, _, _ := getWindowTextLength.Call(uintptr(c.h))
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	getWindowText.Call(uintptr(c.h), uintptr(unsafe.Pointer(&buf[0])), n+1)
	return syscall.UTF16ToString(buf)
}

func (c *Control) Focus() { setFocus.Call(uintptr(c.h)) }

func (w *Window) Field(text string) *Control {
	return w.child("EDIT", wsTabStop|wsBorder|esAutoHScroll, 0, text)
}

// Windowed reports that this process has no console, which is what a build for
// the desktop looks like: a GUI-subsystem binary is double-clicked and cannot be
// handed a flag, so the front end it wants has to be read off the build itself.
func Windowed() bool {
	h, _, _ := getConsoleWindow.Call()
	return h == 0
}

// dismissOnEndSession closes an open question before its window ends with the
// session. Only the presenter build links the question dialogs, and
// taskdialog_windows.go sets it there.
var dismissOnEndSession = func() {}

var (
	endSessionMu    sync.Mutex
	endSessionHooks []func()
)

// OnEndSession runs f when the session end commits or Restart Manager closes
// one of this process's windows, before that window closes.
func OnEndSession(f func()) {
	endSessionMu.Lock()
	defer endSessionMu.Unlock()
	endSessionHooks = append(endSessionHooks, f)
}

func endingSession() {
	endSessionMu.Lock()
	hooks := slices.Clone(endSessionHooks)
	endSessionMu.Unlock()
	for _, f := range hooks {
		f()
	}
}

func dispatch(hwnd, msg, wparam, lparam uintptr) uintptr {
	live.Lock()
	w := byHwnd[syscall.Handle(hwnd)]
	live.Unlock()
	if w == nil {
		r, _, _ := defWindowProc.Call(hwnd, msg, wparam, lparam)
		return r
	}
	switch msg {
	case 0x0011: // WM_QUERYENDSESSION: defer cleanup until shutdown commits.
		return 1
	case 0x0016: // WM_ENDSESSION: FALSE is a cancelled shutdown.
		if wparam != 0 {
			endingSession()
			dismissOnEndSession()
			w.Close()
		}
		return 0
	case 0x0010: // WM_CLOSE: the person's close.
		if w.closing != nil && w.closing() {
			return 0
		}
	case wmDestroy:
		w.unhookDesktopSwitches()
		if w.sessionChange != nil {
			wtsUnregisterSessionNotification.Call(uintptr(w.h))
			w.sessionChange = nil
		}
		postQuit.Call(0)
		return 0
	case wmSize:
		if w.size != nil {
			w.resized()
		}
		return 0
	case wmGetMinMaxInfo:
		if w.setMinimumTrackSize(lparam) {
			return 0
		}
	case wmSettingChange, wmThemeChanged:
		w.refreshFrame()
	case wmCommand:
		if do := w.click[controlID(wparam)]; do != nil {
			do()
		}
		return 0
	case wmWtsSessionChange:
		if w.sessionChange != nil {
			switch wparam {
			case wtsSessionLock:
				w.sessionChange(true)
			case wtsSessionUnlock:
				w.sessionChange(false)
			}
		}
		return 0
	case wmCopyData:
		if kind, data := receiveCopyData(lparam); kind == showHandoffKind && data != nil {
			return showOnRequest(w.visible, w.minimized, w.show)
		}
		if w.copyData != nil {
			kind, data := receiveCopyData(lparam)
			if data != nil && w.copyData(kind, data) {
				return 1
			}
		}
		return 0
	case wmQueued:
		w.mu.Lock()
		todo := w.queued
		w.queued = nil
		w.mu.Unlock()
		for _, f := range todo {
			f()
		}
		return 0
	case wmCtlColorStatic, wmCtlColorEdit:
		colour, ok := w.tint[syscall.Handle(lparam)]
		if !ok {
			colour = inkText
		}
		setTextColor.Call(wparam, uintptr(colour))
		setBkColor.Call(wparam, paper)
		return uintptr(w.brush)
	}
	r, _, _ := defWindowProc.Call(hwnd, msg, wparam, lparam)
	return r
}

// controlID is LOWORD(wParam) of a WM_COMMAND, which is the id child windows
// are created with. The high word says what the control did and we do not ask.
func controlID(wparam uintptr) int32 { return int32(wparam & 0xFFFF) }

func utf16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("")
	}
	return p
}
