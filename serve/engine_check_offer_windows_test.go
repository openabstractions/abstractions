//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// offerCheck stages the stable-diffusion.cpp package root as a person's
// installation holds it: its shipped declaration words, a manifest that
// states no base amount, and a models.json offer whose three files it
// writes, beside the person's own runtime.
func offerCheck(t *testing.T) *offerFixture {
	t.Helper()
	pkg := stageSdPackage(t, t.TempDir(), "")
	shipped, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "sdcpp", "manifest"), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg.root, packageDeclarationFile), shipped, 0o600); err != nil {
		t.Fatal(err)
	}
	// The picture package states its amount by its parts' files alone.
	manifestPath := filepath.Join(pkg.root, enginePackageManifest)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	stated := []byte(`,"base":1048576}`)
	if !bytes.Contains(raw, stated) {
		t.Fatalf("the stand-in manifest states no base: %s", raw)
	}
	if err := os.WriteFile(manifestPath, bytes.Replace(raw, stated, []byte(`}`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	// The person's three files, and the offer that names them.
	held := t.TempDir()
	var files []string
	var offered []string
	for _, role := range []string{"diffusion_model", "text_encoder", "vae"} {
		body := []byte("stand-in " + role + " weights")
		path := filepath.Join(held, role+".safetensors")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
		sum := sha256.Sum256(body)
		offered = append(offered, fmt.Sprintf(`{"role":%q,"name":%q,"artifact":{"digest":"sha256:%s","size":%d},"sources":[{"scheme":"https","locator":"https://example.invalid/%s.safetensors"}],"path":%q}`,
			role, role+".safetensors", hex.EncodeToString(sum[:]), len(body), role, role+".safetensors"))
	}
	const model = "standin-picture"
	models := fmt.Sprintf(`{"offers":[{"model":%q,"title":"Stand-in picture","engine":"sdcpp","modalities":["image"],"license":"Apache-2.0","files":[%s]}]}`,
		model, strings.Join(offered, ","))
	if err := os.WriteFile(filepath.Join(pkg.root, packageOffersFile), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSums(t, pkg.root)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	f := &offerFixture{files: files, root: pkg.root, person: person.endpoint,
		tools: buildOpenAbstractionsWith(t, true), temp: shortTemp(t), account: t.TempDir()}
	t.Cleanup(func() {
		for _, name := range []string{"modelhost-media", setupPictureProviderName} {
			if state := declarationState(t, person.endpoint, name); state != nil {
				t.Errorf("the person's runtime lists %s: %+v", name, state)
			}
		}
	})
	return f
}

// offerFixture is a staged picture package root, the three files of its
// offer, the person's runtime, and the TEMP and account folder engine check
// runs with.
type offerFixture struct {
	files                              []string
	root, person, tools, temp, account string
	// output, when set, is the folder the check writes its answers to.
	output string
}

// command is engine check on the root's picture provider with words after
// --, run as the person runs it from a short TEMP.
func (f *offerFixture) command(t *testing.T, words ...string) *exec.Cmd {
	args := []string{"engine", "check", f.root, "--json", "--provider", "modelhost-media"}
	if f.output != "" {
		args = append(args, "--output", f.output)
	}
	args = append(append(args, "--"), words...)
	cmd := exec.CommandContext(t.Context(), f.tools, args...)
	cmd.Env = append(os.Environ(), "TMP="+f.temp, "TEMP="+f.temp, "LOCALAPPDATA="+f.account, "ABSTRACTION_RUNTIME_ENDPOINT="+f.person)
	return cmd
}

// check runs the check and answers its cases by name.
func (f *offerFixture) check(t *testing.T, words ...string) map[string]engineCase {
	t.Helper()
	results, err := f.run(t, words...)
	if err != nil {
		t.Fatal(err)
	}
	return results
}

// run is check for a goroutine of the test: it answers what failed.
func (f *offerFixture) run(t *testing.T, words ...string) (map[string]engineCase, error) {
	cmd := f.command(t, words...)
	var out, diagnostics strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	runErr := cmd.Run()
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		return nil, fmt.Errorf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
	}
	var lines strings.Builder
	if err := printEngineCheck(&lines, report); err != nil {
		return nil, err
	}
	t.Logf("%s%s", lines.String(), diagnostics.String())
	results := map[string]engineCase{}
	for _, c := range report.Cases {
		results[c.Case] = c
	}
	return results, nil
}

// fileState is what the check must leave of a named file: its bytes, size,
// time, file identity and number of names.
type fileState struct {
	body         string
	size         int64
	modified     time.Time
	volume       uint32
	index, links uint64
}

func readFileState(t *testing.T, path string) fileState {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var by windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &by); err != nil {
		t.Fatal(err)
	}
	return fileState{body: string(body), size: info.Size(), modified: info.ModTime(), volume: by.VolumeSerialNumber,
		index: uint64(by.FileIndexHigh)<<32 | uint64(by.FileIndexLow), links: uint64(by.NumberOfLinks)}
}

// scratchLeft is the engine check scratch folders and locks left under
// temp, and every file there that is one of files by identity.
func scratchLeft(t *testing.T, temp string, files []string) []string {
	t.Helper()
	var left []string
	err := filepath.WalkDir(temp, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && filepath.Base(filepath.Dir(path)) == engineCheckScratchName && engineCheckScratchID.MatchString(entry.Name()) {
			left = append(left, path)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		for _, file := range files {
			if same, err := fileid.SameFile(path, file); err == nil && same {
				left = append(left, path)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return left
}

// TestEngineCheckStartsAPictureProviderAlone checks the installed picture
// package root with no file of its offer: the check starts its provider,
// which serves the models its recipes name, and says it made no picture.
func TestEngineCheckStartsAPictureProviderAlone(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	f := offerCheck(t)
	picture := rootCallCase("modelhost-media", imageContract)
	results := f.check(t)
	if start := results[rootStartCase("modelhost-media")]; start.Result != enginePass {
		t.Errorf("the start without files: %s %s", start.Result, start.Reason)
	}
	if got := results[picture]; got.Result != engineIncomplete || !strings.Contains(got.Reason, "made no picture") {
		t.Errorf("the picture without files: %s %s", got.Result, got.Reason)
	}
}

// TestEngineCheckMakesAPictureFromAnOffersFiles names the offer's files
// after --: the check holds them in a picture store of its own, which an
// inventoryd it declares on its own runtime reads by the SHA-256 the check
// computed; the runtime hosts the offer by its recipe, and the check makes
// one picture and reads it back. The person's runtime gets no declaration
// and no question, the files stay as they were, and the scratch folder and
// its links are gone when the check ends.
func TestEngineCheckMakesAPictureFromAnOffersFiles(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	f := offerCheck(t)
	f.output = filepath.Join(t.TempDir(), "answers")
	var before []fileState
	for _, file := range f.files {
		before = append(before, readFileState(t, file))
	}
	picture := rootCallCase("modelhost-media", imageContract)
	results := f.check(t, f.files...)
	for _, name := range []string{rootStartCase("modelhost-media"), picture} {
		if results[name].Result != enginePass {
			t.Errorf("%s: %s %s", name, results[name].Result, results[name].Reason)
		}
	}
	got := results[picture].Reason
	if !strings.Contains(got, "read back whole") || !strings.Contains(got, "whole call ") || !strings.Contains(got, "measured by the check") {
		t.Errorf("the picture case: %s", got)
	}
	t.Run("the answer in --output", func(t *testing.T) {
		written := filepath.Join(f.output, "modelhost-media-standin-picture-image.png")
		body, err := os.ReadFile(written)
		if err != nil || !bytes.HasPrefix(body, []byte("\x89PNG")) || !strings.Contains(got, "written to "+written) {
			t.Errorf("the picture in %s: %d bytes, %v; the case: %s", written, len(body), err, got)
		}
	})
	t.Run("the person's runtime", func(t *testing.T) {
		for _, name := range []string{"modelhost-media", setupPictureProviderName} {
			if state := declarationState(t, f.person, name); state != nil {
				t.Errorf("the person's runtime lists %s: %+v", name, state)
			}
		}
		// The check's providers keep their account folders in its scratch
		// folder: nothing reaches the account's own.
		var wrote []string
		//unchecked: a folder that cannot be walked shows as written below
		_ = filepath.WalkDir(f.account, func(path string, entry fs.DirEntry, err error) error {
			if path != f.account {
				wrote = append(wrote, path)
			}
			return err
		})
		if len(wrote) != 0 {
			t.Errorf("the check wrote into the account's folder: %s", strings.Join(wrote, ", "))
		}
	})
	t.Run("no question", func(t *testing.T) {
		for _, command := range []string{"pending", "permissions"} {
			var output, diagnostics strings.Builder
			if err := questionsCommand([]string{command, "--json", "--endpoint", f.person}, &output, &diagnostics); err != nil {
				t.Fatalf("questions %s: %v %s", command, err, diagnostics.String())
			}
			var page struct {
				Records []json.RawMessage `json:"records"`
			}
			if err := json.Unmarshal([]byte(output.String()), &page); err != nil || len(page.Records) != 0 {
				t.Errorf("questions %s on the person's runtime: %s %v", command, output.String(), err)
			}
		}
	})
	t.Run("the named files", func(t *testing.T) {
		for i, file := range f.files {
			if after := readFileState(t, file); after != before[i] || after.links != 1 {
				t.Errorf("%s: before %+v, after %+v", file, before[i], after)
			}
		}
	})
	t.Run("the scratch folder", func(t *testing.T) {
		if left := scratchLeft(t, f.temp, f.files); len(left) != 0 {
			t.Errorf("the check left %s", strings.Join(left, ", "))
		}
	})
}

// TestAStoppedEngineCheckLeavesNoLinkToAnOffersFiles kills a check once it
// holds the offer's files. The next check removes the killed check's scratch
// folder with its links, and each file has its one name again.
func TestAStoppedEngineCheckLeavesNoLinkToAnOffersFiles(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	f := offerCheck(t)
	first := f.command(t, f.files...)
	var diagnostics strings.Builder
	first.Stdout, first.Stderr = &diagnostics, &diagnostics
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- first.Wait() }()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for linked := false; !linked; {
		select {
		case err := <-exited:
			t.Fatalf("the check ended before it held the files: %v\n%s", err, diagnostics.String())
		case <-t.Context().Done():
			t.Fatal("the check never held the files")
		case <-tick.C:
			linked = readFileState(t, f.files[0]).links > 1
		}
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	if left := scratchLeft(t, f.temp, f.files); len(left) == 0 {
		t.Fatal("the killed check left no scratch folder to remove")
	}
	f.check(t)
	if left := scratchLeft(t, f.temp, f.files); len(left) != 0 {
		t.Errorf("the next check left %s", strings.Join(left, ", "))
	}
	for _, file := range f.files {
		if links := readFileState(t, file).links; links != 1 {
			t.Errorf("%s has %d names after the next check", file, links)
		}
	}
}

// accountProviderEndpoint is the address a provider endpoint name has for
// this account when a runtime names it from the words alone, as the
// person's runtime does.
func accountProviderEndpoint(t *testing.T, name string) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return listen.Endpoint("user-" + user.User.Sid.String() + "-" + name)
}

// TestTwoEngineChecksAtOnceKeepTheirOwnEndpoints runs two checks of one
// picture offer at once while another listener holds the person's
// oa_setup_picture and modelhost-media addresses. Each check's picture store
// and provider listen at addresses of its own; both make their picture, and
// both leave no scratch folder and no link.
func TestTwoEngineChecksAtOnceKeepTheirOwnEndpoints(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	f := offerCheck(t)
	for _, name := range []string{"oa_setup_picture", "modelhost-media"} {
		l, err := listen.Listen(accountProviderEndpoint(t, name))
		if err != nil {
			// The person's own provider holds it: that is the other listener.
			t.Logf("%s is held already: %v", name, err)
			continue
		}
		t.Cleanup(func() { _ = l.Close() })
	}
	picture := rootCallCase("modelhost-media", imageContract)
	var wg sync.WaitGroup
	results := make([]map[string]engineCase, 2)
	failures := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], failures[i] = f.run(t, f.files...)
		}()
	}
	wg.Wait()
	for i := range results {
		if failures[i] != nil {
			t.Errorf("check %d: %v", i+1, failures[i])
			continue
		}
		for _, name := range []string{rootStartCase("modelhost-media"), picture} {
			if got := results[i][name]; got.Result != enginePass {
				t.Errorf("check %d, %s: %s %s", i+1, name, got.Result, got.Reason)
			}
		}
	}
	if left := scratchLeft(t, f.temp, f.files); len(left) != 0 {
		t.Errorf("the checks left %s", strings.Join(left, ", "))
	}
	for _, file := range f.files {
		if links := readFileState(t, file).links; links != 1 {
			t.Errorf("%s has %d names after the checks", file, links)
		}
	}
}

// TestEngineCheckSaysWhyThePictureProviderClosed holds an offer's files for
// the real picture provider program and gives it a word it refuses before
// it would start its engine: the picture case says the provider closed and
// why, in the provider's own last line.
func TestEngineCheckSaysWhyThePictureProviderClosed(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	f := offerCheck(t)
	picture := rootCallCase("modelhost-media", imageContract)
	got := f.check(t, append(slices.Clone(f.files), "--part", "refused")...)[picture]
	want := `the provider ended with exit status 2: modelhostd serve --media-package: --part "refused" is not ROLE=ABSOLUTE-PATH`
	if got.Result != engineFail || !strings.Contains(got.Reason, "provider:closed") || !strings.Contains(got.Reason, want) {
		t.Fatalf("the picture case: %s %s", got.Result, got.Reason)
	}
}
