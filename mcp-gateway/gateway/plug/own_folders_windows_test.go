package plug

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestInFoldersSeesAShortName(t *testing.T) {
	own := filepath.Join(t.TempDir(), "OpenAbstractions Programs")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(own, "plug.exe")
	if err := os.WriteFile(program, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := windows.UTF16PtrFromString(own)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(u, &buf[0], uint32(len(buf)))
	short := windows.UTF16ToString(buf[:n])
	if err != nil || n == 0 || short == own {
		t.Skipf("this volume keeps no short names: %v", err)
	}
	if !InFolders(filepath.Join(short, "plug.exe"), []string{own}) {
		t.Errorf("the short spelling %s of a program in %s was not inside it", short, own)
	}
	if !SameProgram(filepath.Join(short, "plug.exe"), program) {
		t.Errorf("the short spelling of %s was another program", program)
	}
}
