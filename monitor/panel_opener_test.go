package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type openerFile struct {
	mode fs.FileMode
	uid  uint32
}

func openerFS(files map[string]openerFile) panelOpenerFS {
	return panelOpenerFS{
		resolve: func(path string) (string, error) {
			if _, ok := files[path]; !ok {
				return "", fs.ErrNotExist
			}
			return path, nil
		},
		lstat: func(path string) (fs.FileMode, uint32, error) {
			f, ok := files[filepath.ToSlash(path)]
			if !ok {
				return 0, 0, fs.ErrNotExist
			}
			return f.mode, f.uid, nil
		},
	}
}

// TestLinuxPanelOpenerIgnoresPath picks the opener by absolute path and root
// ownership; an xdg-open on PATH is never read.
func TestLinuxPanelOpenerIgnoresPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	folders := map[string]openerFile{"/": {fs.ModeDir | 0o755, 0}, "/usr": {fs.ModeDir | 0o755, 0}, "/usr/bin": {fs.ModeDir | 0o755, 0}}
	with := func(extra map[string]openerFile) map[string]openerFile {
		all := map[string]openerFile{}
		for k, v := range folders {
			all[k] = v
		}
		for k, v := range extra {
			all[k] = v
		}
		return all
	}
	if _, err := panelOpener(openerFS(with(nil))); !errors.Is(err, errNoPanelOpener) {
		t.Fatalf("no opener at its absolute path, with one on PATH: %v", err)
	}
	got, err := panelOpener(openerFS(with(map[string]openerFile{"/usr/bin/gio": {0o755, 0}})))
	if err != nil || len(got) != 2 || got[0] != "/usr/bin/gio" || got[1] != "open" {
		t.Fatalf("gio opener: %v %v", got, err)
	}
	got, err = panelOpener(openerFS(with(map[string]openerFile{"/usr/bin/xdg-open": {0o755, 0}, "/usr/bin/gio": {0o755, 0}})))
	if err != nil || len(got) != 1 || got[0] != "/usr/bin/xdg-open" {
		t.Fatalf("xdg-open first: %v %v", got, err)
	}
	for name, files := range map[string]map[string]openerFile{
		"owned by the person": with(map[string]openerFile{"/usr/bin/xdg-open": {0o755, 1000}}),
		"group-writable":      with(map[string]openerFile{"/usr/bin/xdg-open": {0o775, 0}}),
		"in a folder others write": func() map[string]openerFile {
			m := with(map[string]openerFile{"/usr/bin/xdg-open": {0o755, 0}})
			m["/usr/bin"] = openerFile{fs.ModeDir | 0o777, 0}
			return m
		}(),
	} {
		if _, err := panelOpener(openerFS(files)); !errors.Is(err, errNoPanelOpener) {
			t.Fatalf("an opener %s was taken: %v", name, err)
		}
	}
}
