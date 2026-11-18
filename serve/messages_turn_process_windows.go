package main

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

// awaitProcessEnd opens the process pid, checks that it is still the one
// created at started, and closes the returned channel when it ends. The
// wait and its handle end with ctx too.
func awaitProcessEnd(ctx context.Context, pid int, started time.Time) (<-chan struct{}, error) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil || created.Nanoseconds() != started.UnixNano() {
		windows.CloseHandle(h)
		if err == nil {
			err = errors.New("messages: the process id names another process")
		}
		return nil, err
	}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	release := context.AfterFunc(ctx, func() { _ = windows.SetEvent(stop) })
	ended := make(chan struct{})
	go func() {
		defer windows.CloseHandle(h)
		defer windows.CloseHandle(stop)
		defer release()
		event, _ := windows.WaitForMultipleObjects([]windows.Handle{h, stop}, false, windows.INFINITE)
		if event == windows.WAIT_OBJECT_0 {
			close(ended)
		}
	}()
	return ended, nil
}
