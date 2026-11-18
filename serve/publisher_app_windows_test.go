package main

import (
	"time"

	"golang.org/x/sys/windows"
)

// publisherAppEnv names the pipe a copy of this binary connects to as an
// app (publisher_grants_windows_test.go).
const publisherAppEnv = "OA_SERVE_PUBLISHER_APP"

// publisherAppMain connects to the pipe, says one byte so Windows names the
// client, and stays until the test closes its end.
func publisherAppMain(name string) int {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 2
	}
	deadline := time.Now().Add(15 * time.Second)
	var h windows.Handle
	for {
		h, err = windows.CreateFile(n, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return 1
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer windows.CloseHandle(h)
	var n1 uint32
	if windows.WriteFile(h, []byte{1}, &n1, nil) != nil {
		return 1
	}
	buf := make([]byte, 1)
	windows.ReadFile(h, buf, &n1, nil)
	return 0
}
