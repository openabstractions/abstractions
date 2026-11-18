package releases

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// placedFolder points this account's Setup folder at a fresh place and makes
// its private helper folder.
func placedFolder(t *testing.T) string {
	t.Setenv("APPDATA", t.TempDir())
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(config, "agent-integrations")
	if err := privatedir.Ensure(folder); err != nil {
		t.Fatal(err)
	}
	return folder
}

// copyFile copies source to target.
func copyFile(t *testing.T, source, target string) {
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// publishedHelper is the published helper of a release kept beside the
// checkout under .forks/release, or the test's own program when this
// checkout keeps none. The test program carries no version, as 0.9.0's
// helper does.
func publishedHelper(t *testing.T, relative string) string {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for ; filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".forks" {
			path := filepath.Join(dir, "release", relative)
			if _, err := os.Stat(path); err == nil {
				return path
			}
			break
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s is not kept here; the test's own unversioned program stands in", relative)
	return self
}

func enrolledAt(path string) EnrolledFunc {
	return func(context.Context, string) (string, bool, error) { return path, true, nil }
}

// A placed, enrolled copy without a package record needs the update to the
// newest release that works with the core, whatever its file version says:
// the test program has none, 0.9.0's helper has none, and preview .4's
// reads 0.9.1.0, the same as the final release.
func TestPlacedCopyOfEveryReleaseNeedsTheUpdate(t *testing.T) {
	sources := map[string]string{
		"no version": "",
		"0.9.0":      filepath.Join("published-packages-1222", "0.9.0", "windows-x64", "openabstractions-mcp.exe"),
		"preview .4": filepath.Join("0.9.1-preview.20261220.4", "build", "work", "core", "payload", "tools", "openabstractions-mcp.exe"),
	}
	for name, relative := range sources {
		t.Run(name, func(t *testing.T) {
			entry, _ := integrations.Named("opencode")
			folder := placedFolder(t)
			path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
			source, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if relative != "" {
				source = publishedHelper(t, relative)
			}
			copyFile(t, source, path)
			code := "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
			table := []Release{
				{UpgradeCode: code, App: "opencode", Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1", Title: "OpenCode"},
				{UpgradeCode: code, App: "opencode", Version: "0.9.1", MinCore: "0.9.1", Installable: true},
			}
			none := func(string) (string, string, bool, error) { return "", "", false, nil }
			installed := InstalledOrPlaced(t.Context(), table, none, PlacedEnrolled(enrolledAt(path)))
			got := Pendings(table, "0.9.1", installed, nil)
			if len(got) != 1 || got[0].Target != 1 || got[0].Installed != PlacedRelease || got[0].Title != "OpenAbstractions for OpenCode" {
				t.Fatalf("the placed copy from %s: %+v", source, got)
			}
		})
	}
}

// A copy counts only while its own agent enrollment names it as enrolled.
// A link, a folder that is not private and a missing folder count as none.
func TestPlacedCopyCountsOnlyWhileItsEnrollmentNamesIt(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("missing folder", func(t *testing.T) {
		t.Setenv("APPDATA", t.TempDir())
		if _, ok, err := PlacedEnrolled(enrolledAt("x"))(t.Context(), "opencode"); ok || err != nil {
			t.Fatalf("no Setup folder read as %v %v", ok, err)
		}
	})
	t.Run("enrollment", func(t *testing.T) {
		path := filepath.Join(placedFolder(t), integrations.HelperImage(entry, "windows"))
		copyFile(t, self, path)
		cases := map[string]EnrolledFunc{
			"another program": enrolledAt(path + ".other"),
			"not enrolled":    func(context.Context, string) (string, bool, error) { return path, false, nil },
			"unreadable":      func(context.Context, string) (string, bool, error) { return "", false, os.ErrPermission },
			"no reader":       nil,
		}
		for name, enrolled := range cases {
			if _, ok, err := PlacedEnrolled(enrolled)(t.Context(), "opencode"); ok || err != nil {
				t.Fatalf("%s: the copy counts (%v)", name, err)
			}
		}
		var asked string
		version, ok, err := PlacedEnrolled(func(_ context.Context, application string) (string, bool, error) {
			asked = application
			return strings.ToUpper(path), true, nil
		})(t.Context(), "opencode")
		if !ok || err != nil || version != PlacedRelease || asked != integrations.HelperBase(entry, "windows") {
			t.Fatalf("the enrolled copy read as %q %v %v (asked %q)", version, ok, err, asked)
		}
	})
	t.Run("link", func(t *testing.T) {
		folder := placedFolder(t)
		target := filepath.Join(folder, "elsewhere.exe")
		copyFile(t, self, target)
		path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
		if err := os.Symlink(target, path); err != nil {
			t.Fatalf("make the link (Developer Mode): %v", err)
		}
		if _, ok, err := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); ok || err != nil {
			t.Fatalf("a link counts: %v", err)
		}
	})
	t.Run("shared folder", func(t *testing.T) {
		t.Setenv("APPDATA", t.TempDir())
		config, _ := layout.SetupConfig()
		folder := filepath.Join(config, "agent-integrations")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
		copyFile(t, self, path)
		if privatedir.CheckDir(folder) == nil {
			t.Fatal("an ordinary temp folder reads as private")
		}
		if _, ok, err := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); ok || err != nil {
			t.Fatalf("a copy in a shared folder counts: %v", err)
		}
	})
}

// RetirePlaced keeps the copy while its enrollment names it or cannot be
// read, and moves it aside under a name the helper cleanup removes once the
// enrollment names another program.
func TestRetirePlacedMovesTheCopyAside(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	folder := placedFolder(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	copyFile(t, self, path)
	unreadable := func(context.Context, string) (string, bool, error) { return "", false, os.ErrPermission }
	for name, enrolled := range map[string]EnrolledFunc{"names it": enrolledAt(path), "unreadable": unreadable, "no reader": nil} {
		if err := RetirePlaced(t.Context(), "opencode", enrolled); !errors.Is(err, ErrPlacedInUse) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("%s: the copy moved: %v", name, err)
		}
	}
	installed := enrolledAt(`C:\Program Files\OpenAbstractions\integrations\` + integrations.HelperImage(entry, "windows"))
	if err := RetirePlaced(t.Context(), "opencode", installed); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the copy stays: %v", err)
	}
	names, _ := filepath.Glob(filepath.Join(folder, ".oa-helper-old-*"))
	if len(names) != 1 {
		t.Fatalf("moved aside: %v", names)
	}
	if err := RetirePlaced(t.Context(), "opencode", installed); err != nil {
		t.Fatalf("with no copy: %v", err)
	}
}

// A copy whose integration package Setup installed no longer counts, while
// its enrollment still names it, and its move aside takes the note along.
func TestPackagedCopyNoLongerCounts(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	folder := placedFolder(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	copyFile(t, self, path)
	if err := MarkPlacedPackaged(t.Context(), "opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); ok || err != nil {
		t.Fatalf("a packaged copy counts: %v", err)
	}
	if err := RetirePlaced(t.Context(), "opencode", enrolledAt(`C:\Program Files\x.exe`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path + packagedSuffix); !os.IsNotExist(err) {
		t.Fatalf("the note stays: %v", err)
	}
}

// Placed copies exist on Windows only: elsewhere an enrolled per-user
// helper is the current connection and reads as no placed copy.
func TestPlacedCopiesAreWindowsOnly(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	folder := placedFolder(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	copyFile(t, self, path)
	saved := placedPlatform
	t.Cleanup(func() { placedPlatform = saved })
	for _, platform := range []string{"darwin", "linux"} {
		placedPlatform = platform
		if _, ok, err := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); ok || err != nil {
			t.Fatalf("%s: a per-user helper reads as a placed copy: %v", platform, err)
		}
	}
}

// A package note counts only as a regular file holding the identity of the
// copy beside it: a note of an earlier copy and a folder in its place do
// not hide a copy.
func TestPackageNoteCountsOnlyForItsCopy(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	folder := placedFolder(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	copyFile(t, self, path)
	note := path + packagedSuffix
	if err := os.WriteFile(note, []byte("an earlier copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); !ok {
		t.Fatal("an earlier copy's note hides the copy")
	}
	if err := MarkPlacedPackaged(t.Context(), "opencode"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); ok {
		t.Fatal("the copy's own note does not count")
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(note, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := PlacedEnrolled(enrolledAt(path))(t.Context(), "opencode"); !ok {
		t.Fatal("a folder in the note's place hides the copy")
	}
	if err := MarkPlacedPackaged(t.Context(), "opencode"); err == nil {
		t.Fatal("a note was made over a folder")
	}
}

// A copy a process runs stays, while the process keeps running, and moves
// aside once it ended.
func TestRunningCopyStays(t *testing.T) {
	entry, _ := integrations.Named("opencode")
	folder := placedFolder(t)
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	copyFile(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "ping.exe"), path)
	child := exec.Command(path, "-n", "600", "127.0.0.1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-ended
	})
	installed := enrolledAt(`C:\Program Files\OpenAbstractions\integrations\` + integrations.HelperImage(entry, "windows"))
	if err := RetirePlaced(t.Context(), "opencode", installed); !errors.Is(err, ErrPlacedInUse) {
		t.Fatalf("a running copy: %v", err)
	}
	select {
	case err := <-ended:
		t.Fatalf("the process of the copy ended: %v", err)
	default:
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the running copy moved: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-ended
	ended <- nil
	if err := RetirePlaced(t.Context(), "opencode", installed); err != nil {
		t.Fatalf("after the process ended: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the copy stays: %v", err)
	}
}
