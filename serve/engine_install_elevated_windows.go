package main

import "golang.org/x/sys/windows"

// installElevated reports a command running with administrator rights; a
// test replaces it.
var installElevated = func() bool { return windows.GetCurrentProcessToken().IsElevated() }
