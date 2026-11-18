package setup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveSourceRefusesAnExistingWriterBeforeInstallation(t *testing.T) {
	source, pin := archiveFixture(t, archiveEntry{name: "program.exe", data: "catalog executable"})
	writer, err := os.OpenFile(source, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	dest := filepath.Join(t.TempDir(), "installed")
	if err := InstallArchive(context.Background(), pin, source, dest); err == nil {
		t.Fatal("source writer remained live during archive admission")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("refused input published an installation: %v", err)
	}
}
