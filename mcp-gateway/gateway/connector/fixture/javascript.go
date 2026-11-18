// Shared test support for staging OA JavaScript packages. No installed state
// or production entry point is owned here.
package fixture

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func CopyTree(t *testing.T, source, target string) {
	t.Helper()
	if err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path != source && entry.Name() == "node_modules" && entry.IsDir() {
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(destination, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		return errors.Join(copyErr, closeErr)
	}); err != nil {
		t.Fatal(err)
	}
}

func FileURL(path string) string {
	path = filepath.ToSlash(path)
	if len(path) >= 2 && path[1] == ':' {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// JavaScriptPackageSources are the generated OA JavaScript packages a test
// stages beside a JavaScript program.
type JavaScriptPackageSources struct {
	Facade    string
	Inference string
	Ipc       string
	Router    string
	Asks      string
	Rights    string
	Storage   string
	Logging   string
	Download  string
	Job       string
}

// FindJavaScriptPackageSources finds the generated JavaScript packages a
// JavaScript program imports.
func FindJavaScriptPackageSources(charterRoot string) (JavaScriptPackageSources, error) {
	var err error
	charterRoot, err = filepath.Abs(charterRoot)
	if err != nil {
		return JavaScriptPackageSources{}, fmt.Errorf("absolute charter root: %w", err)
	}
	var sources JavaScriptPackageSources

	// The private workspace keeps generated packages under openabstractions-flat.
	// A public workflow checks the layer repositories out beside the charter
	// repository, as the facade binding workflow does.
	layouts := [][10]string{
		{
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-facade", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-inference", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-identity", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-router", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-asks", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-rights", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-storage", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-logging", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-download", "javascript"),
			filepath.Join(charterRoot, "openabstractions-flat", "abstraction-job", "javascript"),
		},
		{
			filepath.Join(filepath.Dir(charterRoot), "abstraction-facade", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-inference", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-identity", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-router", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-asks", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-rights", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-storage", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-logging", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-download", "javascript"),
			filepath.Join(filepath.Dir(charterRoot), "abstraction-job", "javascript"),
		},
	}
	if info, err := os.Stat(filepath.Join(charterRoot, "openabstractions-flat", "abstraction-identity")); err == nil {
		if !info.IsDir() {
			return JavaScriptPackageSources{}, fmt.Errorf("private workspace marker is not a directory")
		}
		// The public charter projects a partial openabstractions-flat tree. A
		// private Identity root identifies the real private layout. A sibling
		// checkout must not conceal a deleted private package.
		layouts = layouts[:1]
	} else if !os.IsNotExist(err) {
		return JavaScriptPackageSources{}, err
	}
	for _, layout := range layouts {
		complete := true
		for _, source := range layout {
			if _, err := os.Stat(filepath.Join(source, "package.json")); err != nil {
				complete = false
				break
			}
		}
		if complete {
			sources.Facade, sources.Inference, sources.Ipc, sources.Router, sources.Asks, sources.Rights = layout[0], layout[1], layout[2], layout[3], layout[4], layout[5]
			sources.Storage, sources.Logging, sources.Download = layout[6], layout[7], layout[8]
			sources.Job = layout[9]
			return sources, nil
		}
	}
	return JavaScriptPackageSources{}, fmt.Errorf("generated JavaScript packages absent from private workspace or public sibling checkouts")
}

// EnvironmentWithout removes inherited fixture overrides before a caller
// supplies its own isolated values.
func EnvironmentWithout(environment []string, names ...string) []string {
	omit := make(map[string]struct{}, len(names))
	for _, name := range names {
		omit[strings.ToUpper(name)] = struct{}{}
	}
	result := make([]string, 0, len(environment))
	for _, item := range environment {
		name, _, _ := strings.Cut(item, "=")
		if _, found := omit[strings.ToUpper(name)]; !found {
			result = append(result, item)
		}
	}
	return result
}

// JavaScriptDependency is one package a staged program loads from
// node_modules. A missing required package skips the test.
type JavaScriptDependency struct {
	Name     string
	Required bool
}

// StageJavaScriptProgram copies the program folder program, a path relative
// to the checkout charterRoot, into a test folder at the same relative path,
// with the generated OA packages under node_modules/@openabstractions and its
// external dependencies, and returns the path of its index.js. The test
// isolation module every JavaScript test loads by its checkout-relative path
// is copied beside it. The dependencies come from the folder modulesVariable
// names, or else from the program's own installed node_modules. A dependency
// nested under an earlier one is taken from there first.
func StageJavaScriptProgram(t *testing.T, charterRoot, program string, packages JavaScriptPackageSources, modulesVariable string, dependencies []JavaScriptDependency) string {
	t.Helper()
	stage := t.TempDir()
	source := filepath.Join(charterRoot, filepath.FromSlash(program))
	isolation := filepath.Join("openabstractions-flat", "abstraction-identity", "javascript", "test")
	if _, err := os.Stat(filepath.Join(charterRoot, isolation)); err == nil {
		CopyTree(t, filepath.Join(charterRoot, isolation), filepath.Join(stage, isolation))
	}
	staged := filepath.Join(stage, filepath.FromSlash(program))
	CopyTree(t, source, staged)
	external := os.Getenv(modulesVariable)
	if external == "" {
		local, err := filepath.Abs(filepath.Join(source, "node_modules"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dependency := range dependencies {
			if _, err := os.Stat(filepath.Join(local, filepath.FromSlash(dependency.Name))); dependency.Required && err != nil {
				t.Skipf("the dependencies of %s are not installed: run npm ci there or set %s", source, modulesVariable)
			}
		}
		external = local
	}
	if !filepath.IsAbs(external) {
		t.Fatalf("%s must be absolute: %s", modulesVariable, external)
	}
	resolve := func(path string) string {
		for range 8 {
			link, err := os.Readlink(path)
			if err != nil {
				return path
			}
			if filepath.IsAbs(link) {
				path = link
			} else {
				path = filepath.Join(filepath.Dir(path), link)
			}
		}
		t.Fatalf("package link chain is too deep: %s", path)
		return ""
	}
	// Installed node_modules can hold junctions: copy each dependency from
	// its resolved package folder.
	var copied []string
	for _, dependency := range dependencies {
		name := filepath.FromSlash(dependency.Name)
		found := ""
		for _, earlier := range copied {
			if nested := resolve(filepath.Join(earlier, "node_modules", name)); exists(nested) {
				found = nested
				break
			}
		}
		if found == "" {
			if direct := resolve(filepath.Join(external, name)); exists(direct) {
				found = direct
			}
		}
		if found == "" {
			if dependency.Required {
				t.Fatalf("dependency %s is absent from %s", dependency.Name, external)
			}
			continue
		}
		target := filepath.Join(staged, "node_modules", name)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		CopyTree(t, found, target)
		copied = append(copied, found)
	}
	modules := filepath.Join(staged, "node_modules", "@openabstractions")
	for _, item := range []struct{ from, name string }{
		{packages.Facade, "facade"}, {packages.Inference, "inference"}, {packages.Ipc, "ipc"},
		{packages.Router, "router"}, {packages.Asks, "asks"}, {packages.Rights, "rights"},
		{packages.Storage, "storage-content"}, {packages.Logging, "logging"},
		{packages.Download, "download-request"}, {packages.Job, "job-acceptance"},
	} {
		CopyTree(t, item.from, filepath.Join(modules, item.name))
	}
	return filepath.Join(staged, "index.js")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
