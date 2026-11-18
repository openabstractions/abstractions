package plugtest

import (
	"context"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest/internal/placewire"
)

// NoRootStep is how a Linux test that needs a fixture placed by root says
// it did not run.
const NoRootStep = "not run: no root step"

// PlaceTree places a fixture file or folder tree through the run's root
// step and answers the new root-owned folder holding it: a file source keeps
// its base name there, a folder source's contents fill it. Links and other
// special files are refused. Without a root step the test is skipped.
func PlaceTree(t testing.TB, source string) string {
	t.Helper()
	info, err := os.Lstat(source)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		return place(t, "", source, "")
	}
	return place(t, "", filepath.Dir(source), filepath.Base(source))
}

// PlaceInto places the files of the folder source into placed, a folder
// PlaceTree answered or one of its subfolders, and answers placed.
func PlaceInto(t testing.TB, placed, source string) string {
	t.Helper()
	return place(t, placed, source, "")
}

// WriteFile writes data as the placed file path, in a folder PlaceTree
// answered, replacing a file already there.
func WriteFile(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, filepath.Base(path)), data, mode); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err == nil {
		Remove(t, path)
	}
	PlaceInto(t, filepath.Dir(path), stage)
}

// Remove removes a placed file or folder.
func Remove(t testing.TB, path string) {
	t.Helper()
	request(t, placewire.Request{Remove: path}, "", "")
}

func place(t testing.TB, into, base, only string) string {
	t.Helper()
	return request(t, placewire.Request{Into: into}, base, only)
}

func request(t testing.TB, ask placewire.Request, base, only string) string {
	t.Helper()
	endpoint := os.Getenv(placewire.Variable)
	if endpoint == "" {
		t.Skip(NoRootStep)
	}
	conn, err := net.Dial("unix", endpoint)
	if err != nil {
		t.Fatalf("the root step at %s: %v", endpoint, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(t.Context(), func() { conn.Close() })
	defer stop()
	out := gob.NewEncoder(conn)
	in := gob.NewDecoder(conn)
	if err := sendTree(out, in, ask, base, only); err != nil {
		t.Fatalf("placing %s: %v", filepath.Join(base, only), err)
	}
	var answer placewire.Placed
	if err := in.Decode(&answer); err != nil {
		t.Fatalf("placing %s: %v", filepath.Join(base, only), err)
	}
	if answer.Err != "" {
		t.Fatalf("placing %s: %s", filepath.Join(base, only), answer.Err)
	}
	return answer.Folder
}

func sendTree(out *gob.Encoder, in *gob.Decoder, ask placewire.Request, base, only string) error {
	if err := out.Encode(ask); err != nil {
		return err
	}
	if ask.Remove != "" {
		return nil
	}
	// The walk reads the tree as slash paths relative to base; a link at its
	// start is refused like a link inside it.
	start := "."
	if only != "" {
		start = filepath.ToSlash(only)
	}
	info, err := os.Lstat(filepath.Join(base, only))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return fmt.Errorf("%s is no regular file or folder", filepath.Join(base, only))
	}
	walk := func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		path := filepath.Join(base, filepath.FromSlash(name))
		switch {
		case d.IsDir():
			return out.Encode(placewire.Entry{Path: name, Folder: true})
		case d.Type().IsRegular():
			return sendFile(out, in, path, name)
		default:
			return fmt.Errorf("%s is no regular file or folder", path)
		}
	}
	if err := fs.WalkDir(os.DirFS(base), start, walk); err != nil {
		return err
	}
	return out.Encode(placewire.Entry{End: true})
}

func sendFile(out *gob.Encoder, in *gob.Decoder, path, rel string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	entry := placewire.Entry{Path: rel, Exec: info.Mode()&0o111 != 0, Size: info.Size(), Sum: [sha256.Size]byte(hash.Sum(nil))}
	if err := out.Encode(entry); err != nil {
		return err
	}
	var want placewire.Want
	if err := in.Decode(&want); err != nil {
		return err
	}
	if !want.Send {
		return nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	buffer := make([]byte, placewire.Chunk)
	var sent int64
	for sent < entry.Size {
		n, err := io.ReadFull(file, buffer[:min(int64(len(buffer)), entry.Size-sent)])
		if err != nil {
			return err
		}
		if err := out.Encode(placewire.Data{Bytes: buffer[:n]}); err != nil {
			return err
		}
		sent += int64(n)
	}
	return nil
}
