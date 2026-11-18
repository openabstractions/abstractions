package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// compiledFixtureImage keeps the built bytes for this test process. Shipped behavior
// is still exercised through a new file at each test's own executable path.
type compiledFixtureImage struct {
	once sync.Once
	body []byte
	err  error
}

func (image *compiledFixtureImage) bytes(t *testing.T, build func(string) error) []byte {
	t.Helper()
	image.once.Do(func() {
		name := "fixture"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(t.TempDir(), name)
		if image.err = build(path); image.err == nil {
			image.body, image.err = os.ReadFile(path)
		}
	})
	if image.err != nil {
		t.Fatal(image.err)
	}
	return image.body
}

func (image *compiledFixtureImage) write(t *testing.T, path string, build func(string) error) {
	t.Helper()
	if err := os.WriteFile(path, image.bytes(t, build), 0o700); err != nil {
		t.Fatal(err)
	}
}
