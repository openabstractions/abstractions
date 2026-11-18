package win

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// TestProgramIconPNG reads a Windows program's own icon as a PNG of the
// asked size with visible pixels, and nothing for a file without one.
func TestProgramIconPNG(t *testing.T) {
	notepad := filepath.Join(os.Getenv("SystemRoot"), "System32", "notepad.exe")
	data := ProgramIconPNG(notepad, 48)
	if data == nil {
		t.Fatal("notepad.exe gave no icon")
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != 48 {
		t.Fatalf("icon %v: %v", img.Bounds(), err)
	}
	visible := 0
	for y := 0; y < 48; y++ {
		for x := 0; x < 48; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a > 0 {
				visible++
			}
		}
	}
	if visible < 100 || visible == 48*48 {
		t.Fatalf("%d of %d pixels visible", visible, 48*48)
	}
	if ProgramIconPNG(`\\server\share\app.exe`, 48) != nil {
		t.Fatal("a share path was read")
	}
}
