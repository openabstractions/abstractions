//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

type pyTorchProgramScenario struct {
	name, answer string
	replacement  []byte
}

// TestPyTorchOperatorProgramReturnsToItsRecordedPath exercises the isolated
// runtime with actual native operator registration and Keep. A rename back
// preserves the accepted file identity. New unsigned images require their own
// answer. The copied testing executable is inert: the declaration is on-demand
// and the test only reads router inventory, never requests inference.
func TestPyTorchOperatorProgramReturnsToItsRecordedPath(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("native operator program proof unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	changed := append(slices.Clone(oldBytes), []byte("\nchanged unsigned fixture image\n")...)
	testPyTorchOperatorProgram(t, oldBytes, registration.VerificationUnverified, []pyTorchProgramScenario{
		{name: "same-file-renamed-back"},
		{name: "same-bytes-new-file", replacement: oldBytes, answer: "not_now"},
		{name: "different-bytes-declined", replacement: changed, answer: "not_now"},
		{name: "different-bytes-kept", replacement: changed, answer: "keep"},
	})
}

// The retained executable payloads are opt-in. Each is read and matched to the
// already checked MSI member's digest before the temporary run. The fixture
// exercises actual Windows program proof in a writable tools folder.
func TestRetainedPyTorchReleaseImagesAtRecordedPath(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("native operator program proof unavailable")
	}
	oldPath := os.Getenv("OA_TEST_PYTORCH_081")
	previewPath := os.Getenv("OA_TEST_PYTORCH_PREVIEW_2")
	if oldPath == "" && previewPath == "" {
		t.Skip("set OA_TEST_PYTORCH_081 and OA_TEST_PYTORCH_PREVIEW_2 to the verified local PyTorch MSI members")
	}
	oldBytes := pyTorchReadPinned(t, oldPath, "917db2258b236945819a2124d97e9ff895033a2af0f88a04f9752d1fd02a1090")
	previewBytes := pyTorchReadPinned(t, previewPath, "67de87802fd8c3db1a0a003977733fdf01de88a53460e3a541e38b3031ee77d1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	standIn, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	testPyTorchOperatorProgram(t, oldBytes, registration.VerificationVerified, []pyTorchProgramScenario{
		{name: "old-signed-file-renamed-back"},
		{name: "old-signed-payload-copied", replacement: oldBytes, answer: "not_now"},
		{name: "unsigned-preview-declined", replacement: previewBytes, answer: "not_now"},
		{name: "unsigned-preview-kept", replacement: previewBytes, answer: "keep"},
		{name: "different-unsigned-file", replacement: standIn, answer: "not_now"},
	})
}

func pyTorchReadPinned(t *testing.T, path, digest string) []byte {
	t.Helper()
	if !filepath.IsAbs(path) {
		t.Fatalf("supply a verified absolute PyTorch member path: %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		t.Fatalf("pinned PyTorch MSI member %s at %q: %v", digest, path, err)
	}
	return data
}

func testPyTorchOperatorProgram(t *testing.T, oldBytes []byte, prior registration.Verification, scenarios []pyTorchProgramScenario) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			// Keep the fixture inside the running test executable's folder. The
			// real review owner requires native containment in that folder.
			tools, err := os.MkdirTemp(filepath.Dir(self), "oa-pytorch-identity-")
			if err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(tools, "pytorchd.exe")
			away := program + ".original"
			t.Cleanup(func() {
				for _, path := range []string{program, away, tools} {
					if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
						t.Error(err)
					}
				}
			})
			if err := os.WriteFile(program, oldBytes, 0600); err != nil {
				t.Fatal(err)
			}
			key := identity.NormalizeSubjectProgram(identity.CanonicalProgramPath(program))
			oldFile, err := fileid.FileKey(program)
			if err != nil {
				t.Fatal(err)
			}
			options, _ := isolatedRuntime(t)
			var directory *applicationDirectory
			previous := runtimeApplicationsComposed
			runtimeApplicationsComposed = func(state string, host *applicationsHost) {
				if state == options.stateDir {
					directory = host.directory
				}
			}
			t.Cleanup(func() { runtimeApplicationsComposed = previous })
			stop := startInferenceRuntime(t, options)
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
			registry, err := machine.ResolveRegistryV3(ctx, local)
			if err != nil {
				t.Fatal(err)
			}
			spec := registry3Candidate(t, pytorchName).Spec
			spec.Program = program
			spec.Providers[0].Services = []string{inference.ImageContract}
			spec.Providers[0].Models = []registration.ScopedModel{{Modality: "image", Model: "oa-pytorch-test"}}
			created, err := registry.WithContext(ctx).Register(spec)
			if err != nil || created.Outcome != registration.OutcomeApplied {
				t.Fatalf("native Register: %+v %v", created, err)
			}
			operator, err := machine.ResolveAsksOperator(ctx, local)
			if err != nil {
				t.Fatal(err)
			}
			initial := pyTorchPendingReview(t, operator, asks.SelfRegisteredNoRequestsKey)
			if initial == nil {
				t.Fatal("operator registration did not ask the person to Keep")
			}
			pyTorchAnswerReview(t, operator, initial.ID, "keep")

			// Resolve anew after restart. Sessions from the earlier runtime
			// must not carry forward to the new native endpoint holder.
			read := func(stage string, active bool, why string) registration.Registration {
				t.Helper()
				readCtx, end := context.WithTimeout(t.Context(), runtimeWait)
				defer end()
				native := client.NewVerified(options.endpoint, runtimeExpectation(t))
				v3, err := native.ResolveRegistryV3(readCtx, local)
				if err != nil {
					t.Fatal(err)
				}
				declarations, err := native.ResolveRegistry(readCtx, local)
				if err != nil {
					t.Fatal(err)
				}
				routes, err := native.ResolveRouter(readCtx, local)
				if err != nil {
					t.Fatal(err)
				}
				tick := time.NewTicker(25 * time.Millisecond)
				defer tick.Stop()
				for {
					listed, err := declarations.WithContext(readCtx).Declarations()
					if err != nil || listed.Outcome != legacy.DeclarationListOutcomePage {
						t.Fatalf("%s registry list: %+v %v", stage, listed, err)
					}
					found := slices.IndexFunc(listed.Declarations, func(s legacy.DeclarationState) bool { return s.Declaration.Name == pytorchName })
					if found < 0 || listed.Declarations[found].Declaration.Program != key {
						t.Fatalf("%s: legacy registry lost the recorded locator: %+v", stage, listed)
					}
					state := listed.Declarations[found]
					if state.Restarts != 0 || state.Readiness == legacy.DeclarationReadinessReady {
						t.Fatalf("%s: inventory-only fixture unexpectedly started its provider: %+v", stage, state)
					}
					hosts, err := routes.HostsContext(readCtx, true)
					if err != nil {
						t.Fatal(err)
					}
					routed := slices.ContainsFunc(hosts.Hosts, func(host routerwire.HostState) bool { return host.Host == pytorchName })
					// The answer follower commits Keep before publishing the route.
					// Read its approval after observing publication so an earlier
					// changed row cannot be paired with the newly active route.
					page, err := v3.WithContext(readCtx).Registrations("", 64)
					if err != nil || page.Outcome != registration.OutcomePage {
						t.Fatalf("%s registry@3: %+v %v", stage, page, err)
					}
					at := slices.IndexFunc(page.Registrations, func(row registration.Registration) bool { return row.Key == key })
					if at < 0 {
						t.Fatalf("%s: registration disappeared: %+v", stage, page)
					}
					row := page.Registrations[at]
					if row.Source != registration.SourceOperator || row.IdentityEvidence != registration.IdentityEvidenceProgram {
						t.Fatalf("%s: lost operator image evidence: %+v", stage, row)
					}
					if row.State == registration.StateEnabled && routed == active && state.Why == why &&
						(!active || state.Readiness == legacy.DeclarationReadinessIdle) {
						t.Logf("%s: registry readiness=%s why=%q router_host=%t", stage, state.Readiness, state.Why, routed)
						return row
					}
					select {
					case <-tick.C:
					case <-readCtx.Done():
						t.Fatalf("%s: registration=%s/%s readiness=%s why=%s routed=%t", stage,
							row.State, row.Verification, state.Readiness, state.Why, routed)
					}
				}
			}

			kept := read("initial Keep", true, "")
			if kept.Verification != prior {
				t.Fatalf("old fixture proof %s, want %s", kept.Verification, prior)
			}
			readFileKey := func(want string) {
				t.Helper()
				image, _, err := directory.programImage(t.Context(), key)
				if err != nil || image == nil || image.FileKey != want {
					t.Fatalf("registry journal image key want %q: %+v %v", want, image, err)
				}
			}
			readFileKey(oldFile)
			// Shut down the runtime before moving the image. Its live custody
			// excludes a rename on Windows. The next runtime reads the same
			// durable operator approval while the executable is absent.
			stop()
			if err := os.Rename(program, away); err != nil {
				t.Fatal(err)
			}
			stop = startInferenceRuntime(t, options)
			operator, err = client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(t.Context(), local)
			if err != nil {
				t.Fatal(err)
			}
			missing := read("missing image", false, programMissingReason)
			if missing.Revision != kept.Revision || missing.Epoch != kept.Epoch ||
				pyTorchPendingReview(t, operator, asks.ProgramReviewKey) != nil || pyTorchPendingReview(t, operator, asks.SelfRegisteredNoRequestsKey) != nil {
				t.Fatal("a missing image discarded the original Keep or asked for review", missing)
			}
			readFileKey(oldFile)
			stop()
			if scenario.replacement == nil {
				if err := os.Rename(away, program); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(program, scenario.replacement, 0600); err != nil {
				t.Fatal(err)
			}
			newFile, err := fileid.FileKey(program)
			if err != nil || (newFile == oldFile) != (scenario.answer == "") {
				t.Fatalf("retained/new file identity: %q -> %q: %v", oldFile, newFile, err)
			}
			stop = startInferenceRuntime(t, options)
			operator, err = client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(t.Context(), local)
			if err != nil {
				t.Fatal(err)
			}
			if scenario.answer == "" {
				restored := read("original file restored", true, "")
				if restored.Revision != kept.Revision || restored.Epoch != kept.Epoch || pyTorchPendingReview(t, operator, asks.ProgramReviewKey) != nil {
					t.Fatal("the original file did not retain its original approval", restored)
				}
				readFileKey(oldFile)
				return
			}
			changed := read("replacement before answer", false, programChangedReason)
			if changed.Revision != kept.Revision || changed.Verification != registration.VerificationChanged {
				t.Fatal("unanswered replacement crossed original Keep", changed)
			}
			readFileKey(oldFile)
			review := pyTorchPendingReview(t, operator, asks.ProgramReviewKey)
			if review == nil || review.ID == initial.ID || !slices.Equal(review.Options, []string{"keep", "not_now"}) {
				t.Fatalf("new file did not receive its own Use it / Not now question: %+v", review)
			}
			content, err := operator.ReadQuestionContentContext(t.Context(), review.ID)
			if err != nil || content.Content == nil {
				t.Fatalf("native question content: %+v %v", content, err)
			}
			slots := content.Content.Slots
			facts, err := asks.ProgramReviewFactsFromSlots(slots)
			if err != nil || len(facts.Targets) != 1 {
				t.Fatalf("native question targets: %+v %v", facts, err)
			}
			target := facts.Targets[0]
			if target.Program != key || target.FileKey != newFile || target.Image != fmt.Sprintf("%x", sha256.Sum256(scenario.replacement)) || !target.Supported {
				t.Fatalf("native question did not identify the current image: %+v", target)
			}
			title, body, details, err := asks.ProgramReviewPresentation(slots)
			if err != nil || title != "Keep allowing Diffusers (pytorchd.exe) to provide services to OpenAbstractions?" || body != review.Text ||
				body != "Use them only if you updated them yourself." || !strings.Contains(details, "Program: "+key) {
				t.Fatalf("runtime's changed-program wording: %q / %q / %q (%v)", title, body, details, err)
			}
			t.Logf("%s: %q %q choices=%v cause=%s", scenario.name, title, body, review.Options, target.Cause)
			pyTorchAnswerReview(t, operator, review.ID, scenario.answer)
			if scenario.answer == "not_now" {
				declined := read("after Not now", false, programChangedReason)
				if declined.Revision != kept.Revision || declined.Epoch != kept.Epoch || declined.Verification != registration.VerificationChanged {
					t.Fatal("decline changed the registration or granted the new image", declined)
				}
				readFileKey(oldFile)
				return
			}
			accepted := read("after Use it", true, "")
			if accepted.Revision == kept.Revision || accepted.Epoch == kept.Epoch || accepted.Verification != registration.VerificationUnverified {
				t.Fatal("current-image Keep did not create a new unsigned approval", accepted)
			}
			readFileKey(newFile)

			// A new directory must recover the exact Keep from storage.
			stop()
			startInferenceRuntime(t, options)
			restored := read("after Keep and restart", true, "")
			readFileKey(newFile)
			want := ownRegistrationKeep{Question: review.ID, RequestedRevision: changed.Revision, CommittedRevision: accepted.Revision}
			record, approval, ok := keptRecord(directory, key)
			if !ok || restored.Revision != accepted.Revision || restored.Epoch != accepted.Epoch ||
				record.Revision != accepted.Revision || approval.KeptGeneration != accepted.Epoch ||
				approval.Pending || approval.Removing || approval.OwnKeep != want {
				t.Fatalf("reopened Keep for %s: revision=%s generation=%s receipt=%+v", review.ID, record.Revision, approval.KeptGeneration, approval.OwnKeep)
			}
		})
	}
}

func pyTorchPendingReview(t *testing.T, operator *askclient.Operator, key string) *askclient.RecordMetadata {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	page, err := operator.ListQuestionsContext(ctx, "", 64)
	if err != nil || page.Outcome.String() != "page" || !page.Complete {
		t.Fatalf("native questions: %+v %v", page, err)
	}
	var matched *askclient.RecordMetadata
	for i := range page.Records {
		record := &page.Records[i]
		if record.Key == key && record.Option == "" {
			if matched != nil {
				t.Fatalf("duplicate question %s: %+v %+v", key, matched, record)
			}
			matched = record
		}
	}
	return matched
}

func pyTorchAnswerReview(t *testing.T, operator *askclient.Operator, id, option string) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	decision, err := operator.AnswerQuestionIfPendingContext(ctx, id, option)
	if err != nil || decision.Outcome.String() != "answered" || decision.Record == nil || decision.Record.Option != option {
		t.Fatalf("native answer %s: %+v %v", option, decision, err)
	}
}
