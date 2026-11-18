//go:build windows && !panel

package win

import (
	"crypto/rand"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var coCreateInstance = ole32.NewProc("CoCreateInstance")

// Every WinRT step of Show runs: the XML document loads and the toast is
// built with its tag, group, quiet flag and expiry. Windows 11 shows a quiet
// toast for an unregistered sender straight into the notification center,
// and older builds refuse only the final IToastNotifier.Show; either way the
// test removes what it showed. A malformed document is refused at load.
func TestToastShowBuildsQuietToastAndRemovesIt(t *testing.T) {
	center, err := OpenToasts("OpenAbstractions.Test.Unregistered", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()
	if _, err := center.Enabled(); err != nil {
		// HRESULT_FROM_WIN32(ERROR_NOT_FOUND): this Windows has no
		// notification platform to keep a setting in, as on a server
		// session without the Windows Push Notifications service.
		if strings.HasSuffix(err.Error(), "0x80070490") {
			t.Skip("not run: no notification platform: the notifier setting is not found")
		}
		t.Fatalf("the notifier setting reads for any sender: %v", err)
	}
	toast := Toast{XML: `<toast><visual><binding template="ToastGeneric"><text>OpenAbstractions test</text></binding></visual></toast>`, Tag: "a1", Group: "g1", Expires: time.Now().Add(time.Minute), Silently: true}
	if err = center.Show(toast); err != nil {
		if errors.Is(err, ErrToastsDisabled) {
			t.Skip("Windows disabled notifications for the test sender before showing the toast")
		}
		if !strings.HasPrefix(err.Error(), "COM call slot 6") {
			t.Fatalf("only IToastNotifier.Show may refuse an unregistered sender: %v", err)
		}
	} else if err := center.Remove("a1", "g1"); err != nil {
		t.Fatalf("the shown test toast must be removable: %v", err)
	}
	toast.XML = "<toast"
	err = center.Show(toast)
	if errors.Is(err, ErrToastsDisabled) {
		t.Skip("Windows disabled notifications for the test sender before loading malformed XML")
	}
	if err == nil || !strings.HasPrefix(err.Error(), "toast XML:") {
		t.Fatalf("a malformed document is refused at load: %v", err)
	}
}

// The activator class object answers COM the way Windows calls it for a
// toast click: CoCreateInstance through the local-server class table, then
// INotificationActivationCallback.Activate with the click's arguments. No
// registry entry is needed while this process holds the registration.
func TestToastActivatorReceivesActivate(t *testing.T) {
	var clsid windows.GUID
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	clsid = *(*windows.GUID)(unsafe.Pointer(&raw[0]))
	got := make(chan string, 1)
	center, err := OpenToasts("OpenAbstractions.Test", &clsid, func(args string) { got <- args })
	if err != nil {
		t.Fatal(err)
	}
	defer center.Close()

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if r, _, _ := coInitializeEx.Call(0, coinitMultithreaded); int32(r) >= 0 { //unchecked: the HRESULT in r1 is the answer; a failed initialization fails CoCreateInstance below
			// The thread leaves the apartment before it unlocks.
			defer windows.CoUninitialize()
		}
		var callback comObject
		if r, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, clsctxLocalServer, uintptr(unsafe.Pointer(&iidNotificationActivator)), uintptr(unsafe.Pointer(&callback))); int32(r) < 0 { //unchecked: the HRESULT in r1 is the answer
			done <- windows.Errno(r)
			return
		}
		defer callback.release()
		app, _ := windows.UTF16PtrFromString("OpenAbstractions.Test")
		args, _ := windows.UTF16PtrFromString("oa-notification:id=a1&a=load&t=t1")
		done <- callback.call(3, uintptr(unsafe.Pointer(app)), uintptr(unsafe.Pointer(args)), 0, 0)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CoCreateInstance did not return")
	}
	select {
	case args := <-got:
		if args != "oa-notification:id=a1&a=load&t=t1" {
			t.Fatal(args)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the activator never received the click")
	}
}

// The toast thread leaves its multithreaded COM apartment before it goes back
// to the runtime's thread pool, so a WebView2 window that later lands on the
// same thread enters its single-threaded apartment.
func TestToastThreadLeavesItsApartment(t *testing.T) {
	ended := make(chan uint32, 1)
	toastThreadEnded = func() {
		hr, _, _ := coInitializeEx.Call(0, coinitApartmentThreaded) //unchecked: the HRESULT in r1 is the answer
		if int32(hr) >= 0 {
			windows.CoUninitialize()
		}
		ended <- uint32(hr)
	}
	t.Cleanup(func() { toastThreadEnded = nil })
	center, err := OpenToasts("OpenAbstractions.Test.Unregistered", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	center.Close()
	select {
	case hr := <-ended:
		if int32(hr) < 0 {
			t.Fatalf("the ending toast thread cannot enter a single-threaded apartment: CoInitializeEx %#x", hr)
		}
	case <-t.Context().Done():
		t.Fatal("the toast thread did not end")
	}
}
