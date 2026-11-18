package setup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestSevenZipPublishWaitsForAReaderOfAnExtractedMember: a reader that opens
// an extracted member without delete sharing, as a real-time scanner does,
// refuses the output folder's rename while it holds the member. The
// extraction publishes once the reader lets go, within the caller's timeout.
func TestSevenZipPublishWaitsForAReaderOfAnExtractedMember(t *testing.T) {
	f := newSevenZipFixture(t)
	released := make(chan struct{})
	command := func(ctx context.Context, tool string, args []string, work string, limit int64) ([]byte, error) {
		out, err := f.command(ctx, tool, args, work, limit)
		if err != nil || f.calls != 3 {
			return out, err
		}
		member := filepath.Join(strings.TrimPrefix(args[2], "-o"), "data", "payload.bin")
		name, err := windows.UTF16PtrFromString(member)
		if err != nil {
			return nil, err
		}
		reader, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			return nil, err
		}
		go func() {
			defer close(released)
			time.Sleep(500 * time.Millisecond)
			windows.CloseHandle(reader)
		}()
		return out, nil
	}
	if err := extractSevenZipWith(t.Context(), f.in, command); err != nil {
		t.Fatal(err)
	}
	<-released
	raw, err := os.ReadFile(filepath.Join(f.in.Destination, "data", "payload.bin"))
	if err != nil || string(raw) != f.contents["data/payload.bin"] {
		t.Fatalf("published member %q: %v", raw, err)
	}
	f.noWork(t)
}

// TestSevenZipPublishEndsWithTheCallersTimeout: a reader that never lets go
// ends the extraction when the caller's context ends, and the owned work is
// removed once the reader closes.
func TestSevenZipPublishEndsWithTheCallersTimeout(t *testing.T) {
	f := newSevenZipFixture(t)
	var reader windows.Handle
	command := func(ctx context.Context, tool string, args []string, work string, limit int64) ([]byte, error) {
		out, err := f.command(ctx, tool, args, work, limit)
		if err != nil || f.calls != 3 {
			return out, err
		}
		name, err := windows.UTF16PtrFromString(filepath.Join(strings.TrimPrefix(args[2], "-o"), "data", "payload.bin"))
		if err != nil {
			return nil, err
		}
		reader, err = windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		return out, err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := extractSevenZipWith(ctx, f.in, command)
	if reader != 0 {
		windows.CloseHandle(reader)
	}
	if err == nil {
		t.Fatal("the extraction published past a reader that never let go")
	}
	if _, statErr := os.Lstat(f.in.Destination); !os.IsNotExist(statErr) {
		t.Fatalf("the destination appeared: %v", statErr)
	}
}
