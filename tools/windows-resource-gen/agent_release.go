package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const agentReleaseRC = "LANGUAGE 0, 0\r\nOA_AGENT_RELEASE RCDATA \"agent-release.json\"\r\n"

// Compile before the existing signing step: .rsrc is part of the signed PE
// image. Resource loading needs no entry point or helper execution.
// buildAgentReleaseObject compiles the agent release document, and the
// program's VERSIONINFO when info is set, into one resource object: the Go
// linker takes a single .rsrc section per program.
func buildAgentReleaseObject(payload, output, arch, vcvars, info string) error {
	return buildNativeDataObject(payload, output, arch, vcvars, "OA_AGENT_RELEASE", "", info)
}

// nativeDataRecipe is the resource script of a native data object whose
// document is dir's agent-release.json, with info's VERSIONINFO appended.
func nativeDataRecipe(resource, dir, panelDir, info string) string {
	recipe := strings.Replace(agentReleaseRC, "OA_AGENT_RELEASE", resource, 1)
	if resource == "OA_INSTALLER_GATEWAY_HISTORY" {
		recipe = fmt.Sprintf("#include \"%s\"\r\nLANGUAGE 0, 0\r\nOA_INSTALLER_GATEWAY_HISTORY RCDATA \"%s\"\r\n", filepath.ToSlash(filepath.Join(panelDir, "panel.rc")), filepath.ToSlash(filepath.Join(dir, "agent-release.json")))
	}
	return recipe + info
}

func buildNativeDataObject(payload, output, arch, vcvars, resource, panelDir, info string) error {
	if resource != "OA_AGENT_RELEASE" && resource != "OA_INSTALLER_GATEWAY_HISTORY" {
		return fmt.Errorf("unknown native data resource")
	}
	if runtime.GOOS != "windows" {
		return fmt.Errorf("agent release resource compilation needs Windows SDK tools")
	}
	if resource == "OA_INSTALLER_GATEWAY_HISTORY" && !filepath.IsAbs(panelDir) {
		return fmt.Errorf("installer history requires the existing absolute Panel resource directory")
	}
	if !filepath.IsAbs(payload) || !filepath.IsAbs(output) || filepath.Base(output) != "rsrc_windows_"+arch+".syso" || (arch != "amd64" && arch != "arm64") {
		return fmt.Errorf("agent release requires absolute JSON and fresh rsrc_windows_ARCH.syso paths")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return fmt.Errorf("agent release object output must be absent")
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(output)
		}
	}()
	body, err := os.ReadFile(payload)
	if err != nil {
		return err
	}
	if len(body) == 0 || len(body) > 262144 || !json.Valid(body) {
		return fmt.Errorf("agent release document must be bounded JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	canonical, err := json.Marshal(value)
	if err != nil || !bytes.Equal(body, canonical) {
		return fmt.Errorf("agent release document must be canonical compact JSON")
	}
	if vcvars == "" {
		vcvars, err = findVCVars64()
		if err != nil {
			return err
		}
	}
	if _, err := os.Stat(vcvars); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(output), ".agent-release-resource-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if resource == "OA_INSTALLER_GATEWAY_HISTORY" {
		if _, err := os.Stat(filepath.Join(panelDir, "panel.rc")); err != nil {
			return err
		}
	}
	recipe := nativeDataRecipe(resource, dir, panelDir, info)
	for name, body := range map[string][]byte{"agent-release.json": body, "agent-release.rc": []byte(recipe)} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			return err
		}
	}
	machine := "X64"
	if arch == "arm64" {
		machine = "ARM64"
	}
	bat := fmt.Sprintf("@echo off\r\ncall \"%s\" >nul || exit /b 1\r\nrc.exe /nologo /fo \"%s\" \"%s\" || exit /b 1\r\ncvtres.exe /NOLOGO /MACHINE:%s /OUT:\"%s\" \"%s\" || exit /b 1\r\n", vcvars, filepath.Join(dir, "agent-release.res"), filepath.Join(dir, "agent-release.rc"), machine, output, filepath.Join(dir, "agent-release.res"))
	path := filepath.Join(dir, "compile.cmd")
	if err := os.WriteFile(path, []byte(bat), 0600); err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe", "/c", path)
	cmd.Dir = dir
	if panelDir != "" {
		cmd.Dir = panelDir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("agent release resource compiler: %w\n%s", err, out)
	}
	if err := sanitizeCOFF(output); err != nil {
		return err
	}
	complete = true
	return nil
}

// integrationManifestFiles are the two manifests an integration helper
// embeds, by file name in its command folder and resource name in its image.
var integrationManifestFiles = []struct{ file, resource string }{
	{"application-manifest.json", "OA_APPLICATION_MANIFEST"},
	{"panel-manifest.json", "OA_PANEL_MANIFEST"},
}

// integrationManifestRC is the resource script that names each manifest as a
// language-neutral RCDATA resource.
func integrationManifestRC(dir, version, file string) (string, error) {
	rc := "LANGUAGE 0, 0\r\n"
	for _, m := range integrationManifestFiles {
		rc += fmt.Sprintf("%s RCDATA \"%s\"\r\n", m.resource, filepath.ToSlash(filepath.Join(dir, m.file)))
	}
	var manifest struct {
		Title string `json:"title"`
	}
	body, err := os.ReadFile(filepath.Join(dir, integrationManifestFiles[0].file))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(body, &manifest); err != nil || manifest.Title == "" {
		return "", fmt.Errorf("%s names no title for the program's ProductName", integrationManifestFiles[0].file)
	}
	if file == "" {
		file = filepath.Base(dir) + ".exe"
	}
	info, err := versionInfoRC(version, resourceIdentity{description: manifest.Title, internal: filepath.Base(dir), original: file, product: manifest.Title})
	if err != nil {
		return "", err
	}
	return rc + info, nil
}

// buildIntegrationObject compiles the application and Panel manifests in dir,
// and the helper's VERSIONINFO, into output, a fresh rsrc_windows_ARCH.syso
// the Go linker adds to the helper built from dir. A manifest that is missing
// or is not JSON stops it.
func buildIntegrationObject(dir, output, arch, version, file, vcvars string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("integration manifests need an absolute folder and an absolute rsrc_windows_ARCH.syso path")
	}
	for _, m := range integrationManifestFiles {
		body, err := os.ReadFile(filepath.Join(dir, m.file))
		if err != nil {
			return err
		}
		if len(body) == 0 || len(body) > 262144 || !json.Valid(body) {
			return fmt.Errorf("%s must be bounded JSON", m.file)
		}
	}
	rc, err := integrationManifestRC(dir, version, file)
	if err != nil {
		return err
	}
	return compileResourceObject(rc, output, arch, vcvars)
}

// buildVersionObject compiles one program's VERSIONINFO into output, a fresh
// syso the Go linker adds to the program: ProductName names the product
// identity reads, and OriginalFilename the program's file.
func buildVersionObject(output, arch, version, product, file, vcvars string) error {
	if product == "" || file == "" || strings.ContainsAny(product+file, "\"\r\n") {
		return fmt.Errorf("a version object needs a plain product and file name")
	}
	rc, err := versionInfoRC(version, resourceIdentity{description: strings.TrimSuffix(file, ".exe"),
		internal: strings.TrimSuffix(file, ".exe"), original: file, product: product})
	if err != nil {
		return err
	}
	return compileResourceObject("LANGUAGE 0, 0\r\n"+rc, output, arch, vcvars)
}

// compileResourceObject compiles rc into output, a fresh rsrc object for the
// Go linker, with the Windows SDK's rc.exe and cvtres.exe.
func compileResourceObject(rc, output, arch, vcvars string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("resource objects need Windows SDK tools")
	}
	if !filepath.IsAbs(output) || (arch != "amd64" && arch != "arm64") || !strings.HasSuffix(filepath.Base(output), "_windows_"+arch+".syso") {
		return fmt.Errorf("a resource object needs an absolute *_windows_ARCH.syso path")
	}
	if err := os.Remove(output); err != nil && !os.IsNotExist(err) {
		return err
	}
	var err error
	if vcvars == "" {
		if vcvars, err = findVCVars64(); err != nil {
			return err
		}
	}
	// Outside the source tree: another build step may be checking that it is clean.
	work, err := toolTempDir("oa-resource-object-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	script, res := filepath.Join(work, "object.rc"), filepath.Join(work, "object.res")
	if err := os.WriteFile(script, []byte(rc), 0o600); err != nil {
		return err
	}
	machine := "X64"
	if arch == "arm64" {
		machine = "ARM64"
	}
	bat := fmt.Sprintf("@echo off\r\ncall \"%s\" >nul || exit /b 1\r\nrc.exe /nologo /fo \"%s\" \"%s\" || exit /b 1\r\ncvtres.exe /NOLOGO /MACHINE:%s /OUT:\"%s\" \"%s\" || exit /b 1\r\n", vcvars, res, script, machine, output, res)
	command := filepath.Join(work, "compile.cmd")
	if err := os.WriteFile(command, []byte(bat), 0o600); err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe", "/c", command)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		os.Remove(output)
		return fmt.Errorf("resource compiler: %w\n%s", err, out)
	}
	if err := sanitizeCOFF(output); err != nil {
		os.Remove(output)
		return err
	}
	return nil
}
