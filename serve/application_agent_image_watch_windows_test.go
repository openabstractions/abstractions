//go:build windows

package main

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileBasicInfo is FILE_BASIC_INFO.
type fileBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
	_                                                       uint32
}

// A stamp without the change journal's sequence number, as on FAT, exFAT or
// an NTFS volume that never had a journal, cannot show a write through a
// mapped view or one whose writer suppresses or restores the file's times.
// Each admission verifies such an image again, and nothing is retained.
func TestAgentImageWithoutChangeJournalIsVerifiedEveryTime(t *testing.T) {
	r := agentImageCacheFixture(t)
	r.d.agentStamp = func(program string) (applicationAgentStamp, error) {
		stamp, err := readApplicationAgentStamp(program)
		stamp.Journal = 0
		return stamp, err
	}
	for range 3 {
		r.admit(t, "binding")
	}
	r.expect(t, 3, 3)
	r.d.agentImages.mu.Lock()
	retained := len(r.d.agentImages.entries)
	r.d.agentImages.mu.Unlock()
	if retained != 0 {
		t.Fatalf("a journal-less stamp left %d verdicts", retained)
	}
}

// A rewrite whose writer suppresses every time update on its handle (-1 in
// FILE_BASIC_INFO) leaves the times as they were and moves the change
// journal's sequence number. The stamp sees it, and the next admission
// verifies again without waiting for the folder watch.
func TestAgentImageRewriteWithSuppressedTimesIsVerifiedAgain(t *testing.T) {
	r := agentImageCacheFixture(t)
	r.admit(t, "binding")
	r.expect(t, 1, 1)
	before, err := readApplicationAgentStamp(r.program)
	if err != nil {
		t.Fatal(err)
	}
	if before.Journal == 0 {
		t.Fatal("the temporary folder's volume keeps no change journal")
	}
	name, err := windows.UTF16PtrFromString(r.program)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), r.program)
	defer f.Close()
	suppress := fileBasicInfo{CreationTime: -1, LastAccessTime: -1, LastWriteTime: -1, ChangeTime: -1}
	if err := windows.SetFileInformationByHandle(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&suppress)), uint32(unsafe.Sizeof(suppress))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("FIRST IMAGE"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := readApplicationAgentStamp(r.program)
	if err != nil {
		t.Fatal(err)
	}
	if after.Written != before.Written || after.Changed != before.Changed || after.Size != before.Size {
		t.Fatalf("the suppressed rewrite moved the times: %+v then %+v", before, after)
	}
	if after.Journal == before.Journal {
		t.Fatal("the change journal did not record the rewrite")
	}
	r.admit(t, "binding")
	r.expect(t, 2, 2)
}
