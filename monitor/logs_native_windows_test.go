//go:build windows

package main

import (
	"testing"

	"golang.org/x/sys/windows"
)

// reportNativeTestEvent writes one Information event to the Windows
// Application log under source, an unregistered event source, as the logging
// service's own tests do. It reports whether the platform has such a log.
func reportNativeTestEvent(t *testing.T, source, message string) bool {
	t.Helper()
	name, err := windows.UTF16PtrFromString(source)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.RegisterEventSource(nil, name)
	if err != nil {
		t.Fatalf("RegisterEventSource: %v", err)
	}
	defer windows.DeregisterEventSource(handle)
	text, err := windows.UTF16PtrFromString(message)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.ReportEvent(handle, windows.EVENTLOG_INFORMATION_TYPE, 0, 1000, 0, 1, 0, &text, nil); err != nil {
		t.Fatalf("ReportEvent: %v", err)
	}
	return true
}
