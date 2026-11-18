package main

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// networkChanges carries one pending network-change notice from the
// system's callback to the armed notice's goroutine.
var networkChanges = make(chan struct{}, 1)

var networkChangeCallback = syscall.NewCallback(func(context, row, kind uintptr) uintptr {
	select {
	case networkChanges <- struct{}{}:
	default:
	}
	return 0
})

// networkChangeNotice arms the system's interface-change notice. Each notice
// calls changed; the goroutine waits on a channel and uses no CPU between
// notices.
func networkChangeNotice(changed func()) (func(), error) {
	var handle windows.Handle
	if err := windows.NotifyIpInterfaceChange(windows.AF_UNSPEC, networkChangeCallback, nil, false, &handle); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-networkChanges:
				changed()
			case <-done:
				return
			}
		}
	}()
	return func() {
		_ = windows.CancelMibChangeNotify2(handle)
		close(done)
	}, nil
}
