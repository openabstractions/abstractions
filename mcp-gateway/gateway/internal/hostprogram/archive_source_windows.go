package hostprogram

import (
	"context"
	"errors"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// OpenSource holds the admitted source object stable while its expected
// bytes and roster are read and while a program started from it runs its
// command. A preexisting writer, a rename and a delete conflict with this
// hold.
func OpenSource(ctx context.Context, name string) (*os.File, error) {
	return openSource(ctx, name, windows.FILE_SHARE_READ)
}

// OpenMovableSource is OpenSource for a long-lived watcher: a rename or
// delete may proceed, so a package can move a running helper aside. The file
// key read below still names the object that was admitted.
func OpenMovableSource(ctx context.Context, name string) (*os.File, error) {
	return openSource(ctx, name, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
}

func openSource(ctx context.Context, name string, share uint32) (*os.File, error) {
	admitted, err := fileid.Open(ctx, fileid.Self, name, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	defer admitted.Close()
	path := admitted.FileID().Path()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	key, err := fileid.FileKeyOf(f)
	if err != nil || key != admitted.FileID().Key() {
		return nil, errors.Join(err, f.Close(), errors.New("archive source changed during admission"))
	}
	return f, nil
}
