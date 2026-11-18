package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-download/go/archive"
	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// pinnedFile is one file the runtime's download service fetches by its
// SHA-256: the publisher's URL, the exact size and the file's name.
type pinnedFile struct {
	url, sha256, name string
	size              int64
	// keepCancelled ends the fetch when the newest attempt was cancelled,
	// where a person's own request asks again under a derived key.
	keepCancelled bool
}

// offerFiles are the downloads of an offer: each of its files by its
// SHA-256 from its first source.
func offerFiles(offer registration.ModelOffer) []pinnedFile {
	out := make([]pinnedFile, 0, len(offer.Files))
	for _, f := range offer.Files {
		var source string
		if len(f.Sources) > 0 {
			source = f.Sources[0].Locator
		}
		out = append(out, pinnedFile{url: source, sha256: strings.TrimPrefix(f.Artifact.Digest, "sha256:"), size: f.Artifact.Size, name: f.Name})
	}
	return out
}

// installedVideoOffer is the installed packages' video offer named set and
// its package's name; tests replace it.
var installedVideoOffer = product.InstalledVideoOffer

// getVideoSet downloads the files of the installed engine package's video
// offer named setName (models host --video-model SET --get): one download
// job per file by its SHA-256, submitted as the person who runs the
// command, so a job an earlier version started under the same request goes
// on. The package's own engine serves the model; nothing is staged here. A
// file an earlier version placed in the models folder, or a set this
// computer already serves, is not fetched again.
func getVideoSet(w *waiting, command string, source endpointSource, machine *client.Machine, setName, credential string, output io.Writer) error {
	set, pkg, ok := installedVideoOffer(setName)
	if !ok {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: no installed engine package offers a video model named %q; install its package with openabstractions engine install", command, setName)}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	folder := filepath.Join(modelplace.ModelsRoot(home), set.Model)
	rides := credentialRides("", nil)
	if credential != "" {
		holder, err := resolveCredentialHolder(machine, source, command, w)
		if err != nil {
			return err
		}
		record, err := findCredential(w, holder, command, credential)
		if err != nil {
			return err
		}
		rides = credentialRides(credential, record.Scope.Targets)
	}
	g := setGetter{
		rides: rides,
		fetch: func(f pinnedFile, _, credential string) error {
			return fetchPinned(w, command, source, machine, f, "", credential, fileProgress(output, f))
		},
		holds:   downloadServiceHolds,
		served:  func() bool { return setServed(w, machine, set.Model) },
		command: command,
		output:  output,
	}
	title, _ := product.VideoOfferWords(set)
	fetched, err := g.getFiles(offerFiles(set), folder)
	if err != nil {
		return err
	}
	if !fetched {
		_, err = fmt.Fprintf(output, "%s is ready: %s already serves it\n", title, pkg)
		return err
	}
	_, err = fmt.Fprintf(output, "%s is downloaded; %s serves it\n", title, pkg)
	return err
}

// setGetter gets a set's files: fetch runs one download job by SHA-256,
// rides names the credential a source carries, and holds asks whether the
// download service's archive lists a copy.
type setGetter struct {
	fetch func(f pinnedFile, dest, credential string) error
	// rides is the credential a source's URL carries, or "".
	rides func(source string) string
	holds func(f pinnedFile) bool
	// served reports whether the set already starts on this PC.
	served  func() bool
	command string
	output  io.Writer
}

// getFiles makes folder hold every file of files that is not already
// there. When one is missing and the set is already served, it fetches
// nothing and reports false: the package has what it starts from, and the
// files it was made from stay where the publisher keeps them.
func (g setGetter) getFiles(files []pinnedFile, folder string) (bool, error) {
	var missing []pinnedFile
	for _, f := range files {
		if same, _ := fileIs(filepath.Join(folder, f.name), f); !same {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return true, nil
	}
	if g.served != nil && g.served() {
		return false, nil
	}
	for _, f := range missing {
		if err := g.place(f, filepath.Join(folder, f.name)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// setServed reports whether this PC's router already starts model
// for video: its pick is resident or would load. An unreadable router reads
// as not served, and the files are fetched.
func setServed(w *waiting, machine *client.Machine, model string) bool {
	call, done := w.call()
	defer done()
	routes, err := machine.ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return false
	}
	pick, err := routes.WithContext(call).Pick(routerclient.PickRequest{Model: model, Profile: "video", Fresh: true})
	if err != nil {
		return false
	}
	return slices.Contains([]string{"resident", "would-load"}, pick.Decision.Verdict)
}

// place makes dest hold f through one download job.
func (g setGetter) place(f pinnedFile, dest string) error {
	if _, err := fmt.Fprintf(g.output, "getting %s (%s) %s\n", f.name, humanBytes(f.size), sourceOf(g.holds, f)); err != nil {
		return err
	}
	return g.fetch(f, dest, g.credentialOf(f.url))
}

// fileIs reports whether path already holds f: its size, then its SHA-256.
func fileIs(path string, f pinnedFile) (bool, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != f.size {
		return false, err
	}
	return verifyDigest("models host", path, f.sha256) == nil, nil
}

// downloadServiceHolds reports whether the download service's archive lists
// a copy of f, after one look at it when its listing names none.
func downloadServiceHolds(f pinnedFile) bool {
	dir, err := archive.StateFor("")
	if err != nil {
		return false
	}
	archive.UseState(dir)
	want := []archive.Want{{SHA256: f.sha256, Bytes: f.size}}
	if done := archive.LookFor(want); done != nil {
		select {
		case <-done:
		case <-time.After(time.Minute):
		}
	}
	return archive.Holds(want)
}

// credentialOf is the credential the source URL carries, or "".
func (g setGetter) credentialOf(source string) string {
	if g.rides == nil {
		return ""
	}
	return g.rides(source)
}

// credentialRides gives, for a source URL, the person's named credential
// when the source's host equals one of the credential's own scope hosts
// (CRED-A3: lower case, trailing dot removed) and the source's port is the
// one that scope host was saved for: a scope host without a port stands for
// the https port. Every other host and port, and any host holding a byte
// above 0x7F, gives "". Download applies the credential only after the
// open source before it answers 401 or 403, and asks the credential's
// applier again for each redirect hop.
func credentialRides(credential string, targets []string) func(source string) string {
	type hostPort struct{ host, port string }
	scopes := make([]hostPort, 0, len(targets))
	for _, t := range targets {
		host, port := t, credentialSchemePort
		if h, p, err := net.SplitHostPort(t); err == nil {
			host, port = h, p
		}
		scopes = append(scopes, hostPort{strings.TrimSuffix(strings.ToLower(host), "."), port})
	}
	return func(source string) string {
		u, err := url.Parse(source)
		if credential == "" || err != nil || u.Scheme != "https" {
			return ""
		}
		host := u.Hostname()
		for i := 0; i < len(host); i++ {
			if host[i] > 0x7F {
				return ""
			}
		}
		port := u.Port()
		if port == "" {
			port = "443"
		}
		if slices.Contains(scopes, hostPort{strings.TrimSuffix(strings.ToLower(host), "."), port}) {
			return credential
		}
		return ""
	}
}

// credentialSchemePort is the port a saved credential's scope host without
// a port stands for. Tests that serve https on another port replace it.
var credentialSchemePort = "443"

// fetchPinned runs one download job for f, as openabstractions download
// does, and gives the verified result the name dest: a hard link from the
// job service where it can make one, else a copy hashed before the rename.
// With dest "" the result stays in the download service.
// sourceOf names where f comes from: the download archive when its listing
// holds f, else the publisher on the internet.
func sourceOf(holds func(pinnedFile) bool, f pinnedFile) string {
	if holds != nil && holds(f) {
		return "from the download archive"
	}
	return "from the internet"
}

// fileProgress reports a file's download job as it moves: the bytes done
// of its size, at most every 5 percent or 15 seconds.
func fileProgress(output io.Writer, f pinnedFile) func(*api.OperationSnapshot) error {
	said := time.Now()
	var saidDone int64
	return func(s *api.OperationSnapshot) error {
		done, total := s.Progress.Done, s.Progress.Total
		if total <= 0 {
			total = f.size
		}
		if done <= 0 || done == saidDone || done < total && done-saidDone < total/20 && time.Since(said) < 15*time.Second {
			return nil
		}
		said, saidDone = time.Now(), done
		_, err := fmt.Fprintf(output, "  %s: %s of %s\n", f.name, humanBytes(done), humanBytes(total))
		return err
	}
}

// afterCancelledKey is the request key a download asks under after the
// attempt of key was cancelled.
func afterCancelledKey(key string, attempt int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00cancelled\x00%d", key, attempt)))
	return "download-" + hex.EncodeToString(sum[:])[:32]
}

func fetchPinned(w *waiting, command string, source endpointSource, machine *client.Machine, f pinnedFile, dest, credential string, progress func(*api.OperationSnapshot) error) error {
	// OA names the credential only after the same file answers 401 or 403
	// without it, so a public file lands open and any app naming it may
	// take the copy (download DL-S15, DL-R54).
	// The source's scheme is its URL's own; the digest proves the bytes.
	scheme := "https"
	if u, err := url.Parse(f.url); err == nil && u.Scheme != "" {
		scheme = u.Scheme
	}
	sources := []request.Source{{Scheme: scheme, Locator: f.url}}
	required := slices.Clone(api.AdmissionGuarantees)
	if credential != "" {
		sources = append(sources, request.Source{Scheme: scheme, Locator: f.url, Credential: credential})
		required = append(required, request.CredentialGuarantees...)
	}
	payload := request.Encode(&request.Request{Artifact: request.Artifact{Digest: "sha256:" + f.sha256, Size: f.size}, Sources: sources})
	label, err := acceptanceprovider.NormalizeLabel(f.name)
	if err != nil {
		label = ""
	}
	submission := api.Submission{Kind: download.Kind, Spec: payload, RequiredGuarantees: required, Label: label}
	jobs, err := resolveAcceptanceRequiring(w, command, source, machine, required)
	if err != nil {
		return err
	}
	call, done := w.call()
	window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).GetHistoryWindow()
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	submission.Identity = api.RequestIdentity{HistoryEpoch: window.HistoryEpoch, Key: submissionKey(submission)}
	operations, err := resolveOperations(w, command, source, machine)
	if err != nil {
		return err
	}
	// A cancelled job takes no further attempt under its key; the next run
	// asks under a key derived from the cancelled one, the same on every
	// run, and follows that chain to its newest key.
	var latest attemptEvidence
	for range maxAttemptProbe {
		latest, err = latestAttempt(w, command, operations, submission.Identity)
		if err != nil {
			return err
		}
		if !latest.found || latest.snapshot == nil || latest.snapshot.State != api.WorkStateCancelled {
			break
		}
		next := afterCancelledKey(submission.Identity.Key, latest.attempt)
		if f.keepCancelled {
			after := submission.Identity
			after.Key = next
			later, err := latestAttempt(w, command, operations, after)
			if err != nil {
				return err
			}
			if !later.found {
				return terminalExit(command, latest.snapshot)
			}
		}
		submission.Identity.Key = next
	}
	submission.Identity.Attempt = latest.attempt
	if latest.found && (latest.sealed || latest.snapshot != nil && latest.snapshot.State == api.WorkStateFailed) {
		submission.Identity.Attempt++
	}
	if _, err := submit(w, command, jobs, submission); err != nil {
		return err
	}
	snapshot, err := follow(w, command, operationsFollower{operations}, submission.Identity, progress)
	if err != nil {
		return err
	}
	if err := terminalExit(command, snapshot); err != nil {
		return err
	}
	if dest == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if linkResults {
		call, done = w.call()
		linked, err := api.NewOperationControlClient(operations.Transport()).WithContext(call).LinkResult(submission.Identity, dest)
		done()
		if err == nil && linked.Outcome == api.LinkOutcomeLinked {
			return nil
		}
	}
	_, err = copyResult(w, command, operations, submission.Identity, dest, func(partial string) error {
		return verifyDigest(command, partial, f.sha256)
	})
	return err
}

// runModelHost runs one modelhostd command and returns its output; a
// failure carries its first line.
func runModelHost(program string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	return runModelHostContext(ctx, program, args)
}

// runModelHostContext runs modelhostd with args until ctx ends and answers
// its output, or the first line it wrote to stderr.
func runModelHostContext(ctx context.Context, program string, args []string) (string, error) {
	var stdout, stderr strings.Builder
	cmd := childproc.Hidden(exec.CommandContext(ctx, program, args...))
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if first == "" {
			return "", err
		}
		return "", errors.New(first)
	}
	return stdout.String(), nil
}
