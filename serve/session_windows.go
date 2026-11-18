package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

type windowMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

type sessionWindow struct {
	handle   uintptr
	done     chan struct{}
	loopErr  error // Published by closing done.
	timedOut atomic.Bool
}

// A hidden top-level window participates in native session/Restart Manager
// shutdown. A message-only window would not receive these notifications.
func startSessionWindow(cancel context.CancelFunc, completed <-chan struct{}, budget time.Duration) (*sessionWindow, error) {
	return startSessionWindowWithMessages(cancel, completed, budget, func(message *windowMessage) (int32, error) {
		result, _, err := oasetup.GetMessage.Call(uintptr(unsafe.Pointer(message)), 0, 0, 0)
		return int32(result), err
	})
}

func startSessionWindowWithMessages(cancel context.CancelFunc, completed <-chan struct{}, budget time.Duration,
	nextMessage func(*windowMessage) (int32, error)) (*sessionWindow, error) {
	w := &sessionWindow{done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer func() { cancel(); close(w.done) }()
		//unchecked: UTF16PtrFromString only fails on an embedded NUL, and this source string is built entirely from decimal digits
		name, _ := windows.UTF16PtrFromString(fmt.Sprintf("OpenAbstractionsHost-%d-%d", os.Getpid(), oasetup.WindowSequence.Add(1)))
		instance, _, err := oasetup.GetModuleHandle.Call(0)
		if instance == 0 {
			ready <- err
			return
		}
		stop := func() {
			cancel()
			timer := time.NewTimer(budget)
			defer timer.Stop()
			select {
			case <-completed:
			case <-timer.C:
				w.timedOut.Store(true)
			}
		}
		callback := syscall.NewCallback(func(hwnd uintptr, message uint32, wp, lp uintptr) uintptr {
			switch message {
			case oasetup.WmQueryEndSession:
				return 1
			case oasetup.WmEndSession:
				if wp != 0 {
					stop()
				}
				return 0
			case oasetup.WmClose:
				stop()
				return 0
			case oasetup.WmDisposeSessionWindow:
				oasetup.DestroyWindow.Call(hwnd)
				return 0
			case oasetup.WmDestroy:
				oasetup.PostQuitMessage.Call(0)
				return 0
			}
			result, _, _ := oasetup.DefaultWindowProc.Call(hwnd, uintptr(message), wp, lp)
			return result
		})
		class := windowClass{Proc: callback, Instance: uintptr(instance), Name: name}
		class.Size = uint32(unsafe.Sizeof(class))
		if result, _, err := oasetup.RegisterWindowClass.Call(uintptr(unsafe.Pointer(&class))); result == 0 {
			ready <- fmt.Errorf("register session window: %w", err)
			return
		}
		defer oasetup.UnregisterWindowClass.Call(uintptr(unsafe.Pointer(name)), uintptr(instance))
		hwnd, _, err := oasetup.CreateWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, uintptr(instance), 0)
		if hwnd == 0 {
			ready <- fmt.Errorf("create session window: %w", err)
			return
		}
		w.handle = hwnd
		defer oasetup.DestroyWindow.Call(hwnd)
		ready <- nil
		var message windowMessage
		for {
			result, err := nextMessage(&message)
			if result == -1 {
				w.loopErr = fmt.Errorf("session message loop: %w", err)
				return
			}
			if result == 0 {
				return
			}
			oasetup.DispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return w, nil
}

func (w *sessionWindow) Close() error {
	resultError := func() error {
		if w.timedOut.Load() {
			return errors.Join(w.loopErr, oasetup.ErrSessionShutdownTimeout)
		}
		return w.loopErr
	}
	select {
	case <-w.done:
		return resultError()
	default:
	}
	var postErr error
	if result, _, err := oasetup.PostMessage.Call(w.handle, oasetup.WmDisposeSessionWindow, 0, 0); result == 0 {
		postErr = fmt.Errorf("close session window: %w", err)
	}
	select {
	case <-w.done:
		return resultError()
	case <-time.After(time.Second):
		return errors.Join(postErr, errors.New("session window close was not observed"))
	}
}

func withSessionShutdown(ctx context.Context, run func(context.Context) error) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	completed := make(chan struct{})
	window, err := startSessionWindow(cancel, completed, 20*time.Second)
	if err != nil {
		return err
	}
	err = run(child)
	close(completed)
	return errors.Join(err, window.Close())
}
