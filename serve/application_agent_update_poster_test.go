package main

import (
	"runtime"
	"testing"
)

// The runtime withdraws the Undo notice a runtime at another folder posted in
// its own book; a program of another name keeps its notice. Windows file
// names compare without case.
func TestAgentUndoPosterIsTheRuntimeAtAnyFolder(t *testing.T) {
	self := `C:\Users\p\AppData\Local\Programs\OpenAbstractions\oa-runtime.exe`
	for poster, want := range map[string]bool{
		self:                                     true,
		`D:\Old\OpenAbstractions\OA-Runtime.exe`: runtime.GOOS == "windows",
		`D:\Old\OpenAbstractions\other.exe`:      false,
		"":                                       false,
	} {
		if got := agentUndoPosterIsRuntime(poster, self); got != want {
			t.Errorf("agentUndoPosterIsRuntime(%q) = %t; want %t", poster, got, want)
		}
	}
}
