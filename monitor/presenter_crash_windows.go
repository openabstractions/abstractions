package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// presenterCrashLinks is the number of names the open file has.
func presenterCrashLinks(f *os.File) (int, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, err
	}
	return int(info.NumberOfLinks), nil
}

// presenterSessionID is this process's session, the one its presenter and its
// question-<session> and crash-output-<session> files belong to.
func presenterSessionID() (uint32, error) {
	var session uint32
	err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
	return session, err
}
