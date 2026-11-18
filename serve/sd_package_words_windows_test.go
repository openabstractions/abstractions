//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The record testdata/package-takeover/modelhost-video-waiting-0.9.0.json
// is the 0.9.0 model host record of modelhost-waiting-0.9.0.json with the
// video set 0.9.0's Setup chose: `models host --video-model SET --get`
// appended `--video-kind sdcpp --video-model SET` to the line
// (cca2f3d2ef:serve/models_host.go:1435), served video@1 with the set's
// video model, and modelhostd's declaration named the sdcpp engine
// (cca2f3d2ef:abstraction-provider-modelhost/go/declaration/declaration.go:66).

// placeSdPackage writes tools\engines\sdcpp\ with a copy of the test binary
// as sdcpp-provider.exe and the package's own declaration.json.
func placeSdPackage(t *testing.T, tools string) string {
	t.Helper()
	root := filepath.Join(tools, enginePackagesDir, "sdcpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "sdcpp-provider.exe")
	copyProgram(t, testProgram(t), program)
	raw, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "sdcpp", "manifest"), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

// placeOldVideoSet writes the places record 0.9.0's model host kept for
// the video set named model in its state folder.
func placeOldVideoSet(t *testing.T, state, model string) {
	t.Helper()
	sdcppOffer(t, model)
	set := modelhost.ModelSet{Name: model}
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelhost.VideoModelPlaces(state, set), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// facetOf is the provider facet name of the registration at program.
func facetOf(t *testing.T, c *carriedTakeover, program, name string) registration.ProviderFacet {
	t.Helper()
	row, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(program))
	if !ok {
		t.Fatalf("no registration at %s", program)
	}
	i := slices.IndexFunc(row.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == name })
	if i < 0 {
		t.Fatalf("the registration at %s has no %s: %+v", program, name, row.Spec.Providers)
	}
	return row.Spec.Providers[i]
}

// A 0.9.0 model host line with chat and a stable-diffusion.cpp video set
// keeps both after the update, whichever package arrives first: the video
// words and the video model reach the package's modelhost-video, the chat
// words stay with modelhost, and an app's rule on modelhost carries to
// modelhost-video. A second pass changes nothing.
func TestVideoWordsReachTheSdPackageInEitherOrder(t *testing.T) {
	for _, sdFirst := range []bool{false, true} {
		name := "llama.cpp first"
		if sdFirst {
			name = "stable-diffusion.cpp first"
		}
		t.Run(name, func(t *testing.T) {
			c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
			placeOldVideoSet(t, filepath.Join(c.tools, "modelhost-state"), "fastwan2.2-ti2v-5b")
			app := c.subject(filepath.Join(c.tools, "video-app.exe"))
			policy := c.run.f.a.rights.policy
			if err := policy.RegisterAction(inference.ActionComplete); err != nil && !strings.Contains(err.Error(), "registered") {
				t.Fatal(err)
			}
			if err := policy.Set(app, inference.ActionComplete, inference.ResourceHost(modelHostName), true); err != nil {
				t.Fatal(err)
			}
			c.p.packageWordRules = c.run.f.a.rights.carryHostRules
			llamaRoot := filepath.Dir(c.program)
			sd := placeSdPackage(t, c.tools)
			standingPackageImage = func(candidate string, _ bool) bool {
				return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
			}
			saved := integrationMachineCheck
			integrationMachineCheck = func(string) error { return nil }
			t.Cleanup(func() { integrationMachineCheck = saved })
			if sdFirst {
				if err := os.Rename(llamaRoot, llamaRoot+".later"); err != nil {
					t.Fatal(err)
				}
				if !c.p.discoverInstallation(t.Context()) {
					t.Fatal("the installation pass did not run")
				}
				if err := os.Rename(llamaRoot+".later", llamaRoot); err != nil {
					t.Fatal(err)
				}
			}
			if !c.p.discoverInstallation(t.Context()) {
				t.Fatal("the installation pass did not run")
			}
			video := facetOf(t, c, sd, "modelhost-video")
			for _, word := range []string{"--video-kind", "--video-model", "fastwan2.2-ti2v-5b", "--state", "--runtime-program"} {
				if !slices.Contains(video.Arguments, word) {
					t.Fatalf("modelhost-video lacks %s: %q", word, video.Arguments)
				}
			}
			if !slices.Contains(video.Models, registration.ScopedModel{Modality: "video", Model: "fastwan2.2-ti2v-5b"}) {
				t.Fatalf("modelhost-video does not list the video set: %+v", video.Models)
			}
			chat := facetOf(t, c, c.program, modelHostName)
			if slices.Contains(chat.Arguments, "--video-model") || slices.ContainsFunc(chat.Models, func(m registration.ScopedModel) bool { return m.Modality == "video" }) {
				t.Fatalf("the video set stayed on modelhost: %q %+v", chat.Arguments, chat.Models)
			}
			if !slices.Contains(chat.Arguments, "--engine-arg") || len(chat.Recipes) == 0 {
				t.Fatalf("modelhost lost its own words: %q", chat.Arguments)
			}
			// The package's chat line serves from the package's own state
			// folder; the old one went with the video words.
			if slices.Contains(chat.Arguments, "--state") {
				t.Fatalf("the package's chat line kept the old state folder: %q", chat.Arguments)
			}
			// The provider finds 0.9.0's placed set through its own path
			// rule on the words it is started with.
			state := video.Arguments[slices.Index(video.Arguments, "--state")+1]
			model := video.Arguments[slices.Index(video.Arguments, "--video-model")+1]
			sdcppOffer(t, model)
			if _, err := os.Stat(modelhost.VideoModelPlaces(state, modelhost.ModelSet{Name: model})); err != nil {
				t.Fatalf("modelhost-video does not find the placed set of 0.9.0 under state %q: %v", state, err)
			}
			if r := policy.ReadRule(app, inference.ActionComplete, inference.ResourceHost("modelhost-video")); r.Record == nil || !r.Record.Rule.Permit {
				t.Fatalf("the app's rule on modelhost did not carry to modelhost-video: %+v", r)
			}
			if c.p.movePackageWords(t.Context()) {
				t.Fatal("a second pass moved words again")
			}
		})
	}
}

// A line whose video kind is torch keeps its words: they belong to the
// PyTorch package, and --video-model-option with them.
func TestTorchVideoWordsStayForPyTorch(t *testing.T) {
	torch := func(text string) string {
		return strings.Replace(text, `"--video-kind",
      "sdcpp",`, `"--video-kind",
      "torch",
      "--video-model-option",
      "decode-dtype=bf16",`, 1)
	}
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true, torch)
	if !slices.Contains(c.before.Arguments, "torch") {
		t.Fatalf("the fixture's line has no torch kind: %q", c.before.Arguments)
	}
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	saved := integrationMachineCheck
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { integrationMachineCheck = saved })
	c.p.discoverInstallation(t.Context())
	video := facetOf(t, c, sd, "modelhost-video")
	if slices.Contains(video.Arguments, "--video-model") || slices.Contains(video.Arguments, "--video-model-option") {
		t.Fatalf("torch video words reached modelhost-video: %q", video.Arguments)
	}
	chat := facetOf(t, c, c.program, modelHostName)
	if !slices.Contains(chat.Arguments, "--video-model-option") {
		t.Fatalf("the torch words left modelhost: %q", chat.Arguments)
	}
}

// A modelhost registration of a program that is neither the installation's
// nor an engine package's keeps its video words and its engine path, and
// the rules on it carry nowhere.
func TestForeignVideoWordsStay(t *testing.T) {
	foreign := filepath.Join(t.TempDir(), "other-host.exe")
	copyProgram(t, testProgram(t), foreign)
	escaped := strings.ReplaceAll(foreign, `\`, `\\`)
	elsewhere := func(text string) string {
		text = regexp.MustCompile(`"[^"]*\\\\modelhostd\.exe"`).ReplaceAllLiteralString(text, `"`+escaped+`"`)
		return strings.Replace(text, `"--video-model",`, `"--video-engine",
      "C:\\elsewhere\\sd-server.exe",
      "--video-model",`, 1)
	}
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true, elsewhere)
	app := c.subject(filepath.Join(c.tools, "video-app.exe"))
	policy := c.run.f.a.rights.policy
	if err := policy.RegisterAction(inference.ActionComplete); err != nil && !strings.Contains(err.Error(), "registered") {
		t.Fatal(err)
	}
	if err := policy.Set(app, inference.ActionComplete, inference.ResourceHost(modelHostName), true); err != nil {
		t.Fatal(err)
	}
	c.p.packageWordRules = c.run.f.a.rights.carryHostRules
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	c.p.discoverInstallation(t.Context())
	before := facetOf(t, c, foreign, modelHostName)
	if !slices.Contains(before.Arguments, "--video-model") || !slices.Contains(before.Arguments, `C:\elsewhere\sd-server.exe`) {
		t.Fatalf("the foreign line lost its video words: %q", before.Arguments)
	}
	if row, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(sd)); ok {
		for _, f := range row.Spec.Providers {
			if slices.Contains(f.Arguments, "--video-model") || slices.Contains(f.Arguments, `C:\elsewhere\sd-server.exe`) {
				t.Fatalf("the foreign words reached %s: %q", f.Name, f.Arguments)
			}
		}
	}
	if r := policy.ReadRule(app, inference.ActionComplete, inference.ResourceHost("modelhost-video")); r.Record != nil {
		t.Fatalf("a rule on the foreign provider carried: %+v", r)
	}
}

// A .23 picture server record, as Setup wrote it through modelhostd's
// declare --media-package (monitor/internal/setup/media_server.go at
// 6d574c63aa), goes to the installed stable-diffusion.cpp package: the
// package's modelhost-media keeps the set under its old name with the
// person's words, and the files the parts name are the same ones.
func TestSdPackageTakesOverThe23PictureServer(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-media-0.9.1-23.json", true)
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, sd) }
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, sd) {
			return nil
		}
		return errors.New("not the package")
	}
	if err := os.RemoveAll(filepath.Dir(c.program)); err != nil {
		t.Fatal(err)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	media := facetOf(t, c, sd, "modelhost-media")
	if !slices.Contains(media.Models, registration.ScopedModel{Modality: "image", Model: "user.Z-Image-Turbo"}) {
		t.Fatalf("the picture set is not listed under its old name: %+v", media.Models)
	}
	for _, word := range []string{"--media-package", "--model", "user.Z-Image-Turbo", "--set"} {
		if !slices.Contains(media.Arguments, word) {
			t.Fatalf("modelhost-media lacks %s: %q", word, media.Arguments)
		}
	}
	for _, part := range []string{"diffusion_model=", "text_encoder=", "vae="} {
		if !slices.ContainsFunc(media.Arguments, func(a string) bool {
			return strings.HasPrefix(a, part) && strings.Contains(a, `\sd\user.Z-Image-Turbo\`)
		}) {
			t.Fatalf("modelhost-media lost its %s file: %q", part, media.Arguments)
		}
	}
	video := facetOf(t, c, sd, "modelhost-video")
	if len(video.Models) != 0 {
		t.Fatalf("modelhost-video lists a model with no video set chosen: %+v", video.Models)
	}
	if _, ok := programRegistrationNow(c.run.d, c.old); ok {
		t.Fatal("the .23 record at modelhostd stayed")
	}
}

// A Block of the person on the 0.9.0 model host holds for the
// stable-diffusion.cpp program after the video words moved to it.
func TestVideoWordsCarryTheBlockOfTheEarlierProgram(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
	policy := c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(c.subject(c.old), use, "*", false); err != nil {
		t.Fatal(err)
	}
	c.p.packageWordRules = c.run.f.a.rights.carryHostRules
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	saved := integrationMachineCheck
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { integrationMachineCheck = saved })
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	if video := facetOf(t, c, sd, "modelhost-video"); !slices.Contains(video.Arguments, "--video-model") {
		t.Fatalf("the video words did not move: %q", video.Arguments)
	}
	if r := policy.ReadRule(c.subject(sd), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the Block on the 0.9.0 model host does not hold for the stable-diffusion.cpp program: %+v", r)
	}
}

// Video words on an installed package's line pass to another package only
// when both have the same maker. Here the llama.cpp package takes the 0.9.0
// model host over, and a stable-diffusion.cpp package with standing but
// from another maker (an unsigned program in a folder others can change)
// gets neither the words nor the rules on modelhost.
func TestVideoWordsPassOnlyToTheSameMaker(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
	app := c.subject(filepath.Join(c.tools, "video-app.exe"))
	policy := c.run.f.a.rights.policy
	if err := policy.RegisterAction(inference.ActionComplete); err != nil && !strings.Contains(err.Error(), "registered") {
		t.Fatal(err)
	}
	if err := policy.Set(app, inference.ActionComplete, inference.ResourceHost(modelHostName), true); err != nil {
		t.Fatal(err)
	}
	c.p.packageWordRules = c.run.f.a.rights.carryHostRules
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	if !c.p.packageStanding(sd, "modelhost-video") {
		t.Fatal("the stable-diffusion.cpp package has no standing")
	}
	chat := facetOf(t, c, c.program, modelHostName)
	if !slices.Contains(chat.Arguments, "--video-model") {
		t.Fatalf("the video words left the llama.cpp package's line: %q", chat.Arguments)
	}
	if row, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(sd)); ok {
		for _, f := range row.Spec.Providers {
			if slices.Contains(f.Arguments, "--video-model") {
				t.Fatalf("the video words reached %s of another maker: %q", f.Name, f.Arguments)
			}
		}
	}
	if r := policy.ReadRule(app, inference.ActionComplete, inference.ResourceHost("modelhost-video")); r.Record != nil {
		t.Fatalf("a rule on modelhost carried to another maker's package: %+v", r)
	}
}

// withPictureServer adds the .23 picture server facet, and its facet
// source, to a 0.9.0 model host record of the same program, as one PC holds
// both after 0.9.0's video set and .23's Setup picture step. The text keeps
// the record's own field order.
func withPictureServer(t *testing.T) func(string) string {
	return func(text string) string {
		var record struct {
			Registration struct{ Key string } `json:"registration"`
		}
		if err := json.Unmarshal([]byte(text), &record); err != nil {
			t.Fatal(err)
		}
		tools := strings.ReplaceAll(filepath.Dir(record.Registration.Key), `\`, `\\`)
		raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", "modelhost-media-0.9.1-23.json"))
		if err != nil {
			t.Fatal(err)
		}
		media := strings.ReplaceAll(string(raw), "{tools_json}", tools)
		between := func(s, from, to string) string {
			i := strings.Index(s, from)
			j := strings.Index(s[i+len(from):], to)
			if i < 0 || j < 0 {
				t.Fatalf("the record has no %q", from)
			}
			return s[i+len(from) : i+len(from)+j]
		}
		provider := between(media, `"providers": [`, "\n   ],\n   \"servers\"")
		source := between(media, `"facet_sources": [`, "\n ],\n \"approval\"")
		text = strings.Replace(text, "\n   ],\n   \"servers\"", ","+provider+"\n   ],\n   \"servers\"", 1)
		return strings.Replace(text, "\n ],\n \"approval\"", ","+source+"\n ],\n \"approval\"", 1)
	}
}

// A PC with a 0.9.0 video set and a .23 picture server on one model host
// registration gives both to the stable-diffusion.cpp package, whichever
// package arrives first: modelhost-media keeps the picture set, and
// modelhost-video gets the video words and set. Neither stays behind.
func TestPictureAndVideoBothReachTheSdPackage(t *testing.T) {
	for _, sdFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "llama.cpp first", true: "stable-diffusion.cpp first"}[sdFirst], func(t *testing.T) {
			c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true, withPictureServer(t))
			var lines []string
			c.p.report = func(err error) { lines = append(lines, err.Error()); t.Log(err) }
			llamaRoot := filepath.Dir(c.program)
			sd := placeSdPackage(t, c.tools)
			standingPackageImage = func(candidate string, _ bool) bool {
				return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
			}
			saved := integrationMachineCheck
			integrationMachineCheck = func(string) error { return nil }
			t.Cleanup(func() { integrationMachineCheck = saved })
			if sdFirst {
				if err := os.Rename(llamaRoot, llamaRoot+".later"); err != nil {
					t.Fatal(err)
				}
				c.p.discoverInstallation(t.Context())
				if err := os.Rename(llamaRoot+".later", llamaRoot); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				c.p.discoverInstallation(t.Context())
			}
			media := facetOf(t, c, sd, "modelhost-media")
			if !slices.Contains(media.Models, registration.ScopedModel{Modality: "image", Model: "user.Z-Image-Turbo"}) {
				t.Fatalf("the picture set is not listed: %+v", media.Models)
			}
			video := facetOf(t, c, sd, "modelhost-video")
			if !slices.Contains(video.Models, registration.ScopedModel{Modality: "video", Model: "fastwan2.2-ti2v-5b"}) || !slices.Contains(video.Arguments, "--video-model") {
				t.Fatalf("the video set did not reach modelhost-video: %q %+v", video.Arguments, video.Models)
			}
			facetOf(t, c, c.program, modelHostName)
			if _, ok := programRegistrationNow(c.run.d, c.old); ok {
				t.Fatal("the earlier record stayed at modelhostd")
			}
			for _, line := range lines {
				if strings.Contains(line, "holds another registration") {
					t.Fatalf("a facet stayed behind: %s", line)
				}
			}
		})
	}
}

// With only the llama.cpp package installed, the takeover hosts 0.9.0's chat
// model and keeps the video words on the chat line. When the
// stable-diffusion.cpp package arrives afterwards, the words move to it.
func TestVideoWordsWaitOnTheChatLineForTheSdPackage(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
	placeOldVideoSet(t, filepath.Join(c.tools, "modelhost-state"), "fastwan2.2-ti2v-5b")
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	saved := integrationMachineCheck
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { integrationMachineCheck = saved })
	sdRoot, away := filepath.Dir(sd), filepath.Join(c.tools, "sdcpp-later")
	if err := os.Rename(sdRoot, away); err != nil {
		t.Fatal(err)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	chat := facetOf(t, c, c.program, modelHostName)
	if len(chat.Recipes) == 0 || !slices.ContainsFunc(chat.Models, func(m registration.ScopedModel) bool { return m.Modality == "chat" }) {
		t.Fatalf("the llama.cpp package hosts no chat model: %+v %+v", chat.Models, chat.Recipes)
	}
	if !slices.Contains(chat.Arguments, "--video-model") || !slices.Contains(chat.Arguments, "fastwan2.2-ti2v-5b") {
		t.Fatalf("the video words left the chat line with no package to take them: %q", chat.Arguments)
	}
	if err := os.Rename(away, sdRoot); err != nil {
		t.Fatal(err)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	if video := facetOf(t, c, sd, "modelhost-video"); !slices.Contains(video.Arguments, "--video-model") {
		t.Fatalf("modelhost-video did not get the video words: %q", video.Arguments)
	}
	if chat := facetOf(t, c, c.program, modelHostName); slices.Contains(chat.Arguments, "--video-model") {
		t.Fatalf("the video words stayed on the chat line: %q", chat.Arguments)
	}
}

// A --residency the person added to the taken-over chat line after the
// takeover leaves the line when the video words move, and one log line names
// it.
func TestMovedVideoWordsNameTheWordsTheyLeaveOut(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
	placeOldVideoSet(t, filepath.Join(c.tools, "modelhost-state"), "fastwan2.2-ti2v-5b")
	sd := placeSdPackage(t, c.tools)
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	saved := integrationMachineCheck
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { integrationMachineCheck = saved })
	sdRoot, away := filepath.Dir(sd), filepath.Join(c.tools, "sdcpp-later")
	if err := os.Rename(sdRoot, away); err != nil {
		t.Fatal(err)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	key := identity.NormalizeSubjectProgram(c.program)
	out := c.run.d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(key)
		if !ok {
			t.Fatal("no registration at the package's program")
		}
		spec, err := s.programSpec(t.Context(), key, entries)
		if err != nil {
			return registration.Change{}, err
		}
		edited, err := cloneRegistrationSpec(spec)
		if err != nil {
			return registration.Change{}, err
		}
		edited.Providers[0].Arguments = append(slices.Clone(edited.Providers[0].Arguments), "--residency", "residency-v1")
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		if approval, ok := s.programApprovals[key]; ok && approval.Revision == record.Revision {
			s.programApprovals = maps.Clone(s.programApprovals)
			approval.Revision = revision
			s.programApprovals[key] = approval
		}
		record.Revision = revision
		s.keepProgramShape(key, record, *edited)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("adding the person's word: %+v", out)
	}
	var lines []string
	savedWarning := takeoverWarning
	takeoverWarning = func(line string) { lines = append(lines, line) }
	t.Cleanup(func() { takeoverWarning = savedWarning })
	if err := os.Rename(away, sdRoot); err != nil {
		t.Fatal(err)
	}
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	if chat := facetOf(t, c, c.program, modelHostName); slices.Contains(chat.Arguments, "--video-model") {
		t.Fatalf("the video words stayed on the chat line: %q", chat.Arguments)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "--residency residency-v1") }) {
		t.Fatalf("no log line names the dropped --residency: %q", lines)
	}
}

// An update from 0.9.0 with the person's placed video set fetches nothing
// and keeps what was there: after the update pass the package's offer of
// that set shows no Download row, the held-offer pass adds no second entry,
// and 0.9.0's places record keeps its bytes.
func TestAnUpdatedVideoSetFetchesNothingAndKeepsItsFiles(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-video-waiting-0.9.0.json", true)
	const set = "fastwan2.2-ti2v-5b"
	state := filepath.Join(c.tools, "modelhost-state")
	placeOldVideoSet(t, state, set)
	places := modelhost.VideoModelPlaces(state, modelhost.ModelSet{Name: set})
	before, err := os.ReadFile(places)
	if err != nil {
		t.Fatal(err)
	}
	sd := placeSdPackage(t, c.tools)
	offers, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "sdcpp", "manifest"), "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(sd), "models.json"), offers, 0o600); err != nil {
		t.Fatal(err)
	}
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, sd)
	}
	saved := integrationMachineCheck
	integrationMachineCheck = func(string) error { return nil }
	t.Cleanup(func() { integrationMachineCheck = saved })
	if !c.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
	video := facetOf(t, c, sd, "modelhost-video")
	offer := sdcppOffer(t, set)
	if !offerServed(offer, []registration.ProviderFacet{video}, "modelhost-video") {
		t.Fatalf("the updated set keeps a Download row: %+v", video.Models)
	}
	if _, err := c.p.reconcileHeldOffers(t.Context(), storageservice.ComposedInventory{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	after := facetOf(t, c, sd, "modelhost-video")
	if !slices.Equal(after.Models, video.Models) || len(after.Recipes) != len(video.Recipes) {
		t.Fatalf("the held-offer pass changed the updated set: %+v %+v", after.Models, after.Recipes)
	}
	if now, err := os.ReadFile(places); err != nil || string(now) != string(before) {
		t.Fatalf("0.9.0's places record changed: %v", err)
	}
}
