package setup

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// Transfer is the setup application's use of the public download/job API.
// Its implementation never reaches into the runtime's private work store.
type Transfer interface {
	Reserve(context.Context, PinnedDownload, string) (WorkIdentity, error)
	Submit(context.Context, PinnedDownload, WorkIdentity) error
	Observe(context.Context, WorkIdentity) (TransferObservation, error)
	// Follow waits at most waitMS for the saved request to change after the
	// cursor after (job CONTRACT.md JOB-N2, FollowWork). On a change the
	// observation's State is the job's state; otherwise it is the follow
	// outcome: unchanged, gap, unknown, forbidden, invalid, unavailable or
	// unsupported. The returned cursor is the next call's after.
	Follow(ctx context.Context, work WorkIdentity, after string, waitMS int64) (TransferObservation, string, error)
	Copy(context.Context, WorkIdentity, io.Writer) (int64, error)
}

// PinnedDownload is resolved from a compiled package catalog or a separately
// approved model manifest. Browser requests carry stable IDs, never this data.
type PinnedDownload struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	Label  string `json:"label"`
}

func (a Artifact) DownloadPin() PinnedDownload {
	return PinnedDownload{URL: a.URL, SHA256: a.SHA256, Bytes: a.Bytes, Label: "Install " + a.InstallIdentity}
}

func (p PinnedDownload) validate() error {
	if p.Bytes <= 0 || len(p.SHA256) != 64 {
		return errors.New("download needs exact positive size and SHA-256")
	}
	if _, err := hex.DecodeString(p.SHA256); err != nil {
		return errors.New("download SHA-256 is not hex")
	}
	if p.Label == "" {
		return errors.New("download label is empty")
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("download source must be a clean HTTPS URL")
	}
	switch u.Host {
	case "github.com":
		if !strings.Contains(u.Path, "/releases/download/") {
			return errors.New("GitHub download needs a release asset path")
		}
	case "huggingface.co":
		if !regexp.MustCompile(`/resolve/[0-9a-f]{40}/`).MatchString(u.Path) {
			return errors.New("Hugging Face download needs a full revision pin")
		}
	default:
		return errors.New("download source host is not approved")
	}
	return nil
}

type TransferObservation struct {
	State   string `json:"state"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Failure string `json:"failure,omitempty"`
	// Cause is the download service's failure cause, such as not_found.
	Cause string `json:"cause,omitempty"`
	// Operation is the public job operation the receipt names.
	Operation string `json:"operation,omitempty"`
}

type PublicTransfer struct {
	Machine *client.Machine
	// LocalOnly keeps coding-model results on this computer for LinkResult.
	LocalOnly     bool
	qualification *qualificationSources
}

// discoverRuntime selects the installed runtime in production. The package's
// TestMain points it at an endpoint nobody serves, so no test reaches the
// runtime installed on the machine running the tests.
var discoverRuntime = client.Discover

func (t PublicTransfer) machine() *client.Machine {
	if t.Machine != nil {
		return t.Machine
	}
	return discoverRuntime()
}

// Reserve obtains and pins both public service bindings and the history epoch
// before the runner journals this identity and before any submission occurs.
func (t PublicTransfer) Reserve(ctx context.Context, p PinnedDownload, key string) (WorkIdentity, error) {
	if err := p.validate(); err != nil {
		return WorkIdentity{}, err
	}
	if key == "" {
		return WorkIdentity{}, errors.New("download request key is empty")
	}
	if file := localPackage(p); file != "" {
		return localPackageWork(key, file), nil
	}
	machine := t.machine()
	need := client.Requirements{Guarantees: api.AdmissionGuarantees}
	if t.LocalOnly {
		need.Scope = client.ScopeLocal
	}
	acceptance, err := machine.ResolveJobAcceptance(ctx, need)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	window, err := acceptance.GetHistoryWindow(ctx)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	operations, err := machine.ResolveJobOperations(ctx, need)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	other, err := operations.GetHistoryWindow(ctx)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	if window.HistoryEpoch != other.HistoryEpoch || window.LogicalOwner != other.LogicalOwner {
		return WorkIdentity{}, errors.New("download acceptance and operations resolve to different histories")
	}
	work := WorkIdentity{Key: key, HistoryEpoch: window.HistoryEpoch,
		Binding: acceptance.Binding(), OperationsBinding: operations.Binding()}
	return work, nil
}

// submission is the download job a saved identity names for p.
func (t PublicTransfer) submission(p PinnedDownload, work WorkIdentity) (api.Submission, error) {
	parsed, err := url.Parse(p.URL)
	if err != nil {
		return api.Submission{}, err
	}
	sources, err := t.downloadSources(p, parsed.Scheme)
	if err != nil {
		return api.Submission{}, err
	}
	id := api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}
	return api.Submission{Identity: id, Kind: download.Kind, RequiredGuarantees: api.AdmissionGuarantees,
		Label: p.Label,
		Spec: request.Encode(&request.Request{Artifact: request.Artifact{Digest: "sha256:" + p.SHA256, Size: p.Bytes},
			Sources: sources})}, nil
}

func (t PublicTransfer) Submit(ctx context.Context, p PinnedDownload, work WorkIdentity) error {
	if err := p.validate(); err != nil {
		return err
	}
	if isLocalPackageWork(work) {
		return nil
	}
	submission, err := t.submission(p, work)
	if err != nil {
		return err
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.Binding)
	if err != nil {
		return unavailable(err)
	}
	result, err := jobs.Submit(ctx, submission)
	if err != nil {
		// A lost reply is not a failed submission. Reconcile the exact saved
		// identity; the caller keeps it in the journal if this remains unknown.
		result, err = jobs.Reconcile(ctx, submission.Identity)
	}
	if err != nil {
		return unavailable(fmt.Errorf("download acceptance remains uncertain: %w", err))
	}
	return acceptanceError(result.Outcome, result.Reason)
}

// GroupTransfer is a Transfer that admits several downloads as one group
// (job CONTRACT.md JOB-Y2, JOB-Y5): every file is accepted or none, the
// files stay staged until every one is complete and then appear together,
// and a cancelled or failed file ends them all.
type GroupTransfer interface {
	SubmitGroup(ctx context.Context, label string, pins []PinnedDownload, works []WorkIdentity) error
}

// SubmitGroup submits the saved first-attempt identities as one set whose
// members form one group. The first file is the parent of the others: Tree on
// it observes the whole group with combined progress (JOB-Y7), and
// cancelling it cancels every file (JOB-Y9). A replay of the same files
// answers the original receipts, and a plain Submit of a member's identity
// with its arguments replays that member. The label is the group's display
// name, the one row the Panel's Activity page shows for the install
// (JOB-Y11). An error reaches the caller, whose next advance replays the set.
func (t PublicTransfer) SubmitGroup(ctx context.Context, label string, pins []PinnedDownload, works []WorkIdentity) error {
	if len(pins) < 2 || len(pins) != len(works) {
		return errors.New("a download group needs two or more files, each with its saved identity")
	}
	set := api.JobSet{Group: true, Label: label}
	for i, p := range pins {
		if err := p.validate(); err != nil {
			return err
		}
		work := works[i]
		if isLocalPackageWork(work) || work.Attempt != 0 || !reflect.DeepEqual(work.Binding, works[0].Binding) {
			return errors.New("a download group takes first attempts on one job binding")
		}
		submission, err := t.submission(p, work)
		if err != nil {
			return err
		}
		member := api.SetMember{Submission: submission}
		if i > 0 {
			member.Parent = "member:1"
		}
		set.Members = append(set.Members, member)
	}
	jobs, err := t.machine().RestoreJobs(ctx, works[0].Binding)
	if err != nil {
		return unavailable(err)
	}
	result, err := jobs.SubmitSet(ctx, set)
	if err != nil {
		return err
	}
	return acceptanceError(result.Outcome, result.Reason)
}

// acceptanceError labels only a service that could not or did not take the
// download as downloads unavailable; a key conflict, refusal or invalid
// request is an ordinary failure.
func acceptanceError(outcome api.AcceptanceOutcome, reason string) error {
	switch outcome {
	case api.AcceptanceOutcomeAccepted:
		return nil
	case api.AcceptanceOutcomeUnavailable, api.AcceptanceOutcomeUnknown, api.AcceptanceOutcomeDefinitelyNotAccepted:
		return unavailable(fmt.Errorf("download acceptance %s: %s", outcome, reason))
	}
	return fmt.Errorf("download acceptance %s: %s", outcome, reason)
}

func (t PublicTransfer) Observe(ctx context.Context, work WorkIdentity) (TransferObservation, error) {
	if isLocalPackageWork(work) {
		return observeLocalPackage(work), nil
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.OperationsBinding)
	if err != nil {
		return TransferObservation{}, err
	}
	result, err := jobs.ObserveWork(ctx, api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt})
	if err != nil {
		return TransferObservation{}, err
	}
	if result.Outcome != api.ObservationOutcomeObserved || result.Snapshot == nil {
		return TransferObservation{State: result.Outcome.String()}, nil
	}
	return snapshotObservation(result.Snapshot), nil
}

// Follow reads the exact saved request through the public FollowWork, which
// answers when the job's state or progress changes or the wait ends.
func (t PublicTransfer) Follow(ctx context.Context, work WorkIdentity, after string, waitMS int64) (TransferObservation, string, error) {
	if isLocalPackageWork(work) {
		return observeLocalPackage(work), "", nil
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.OperationsBinding)
	if err != nil {
		return TransferObservation{}, "", err
	}
	page, err := jobs.FollowWork(ctx, api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}, after, waitMS)
	if err != nil {
		return TransferObservation{}, "", err
	}
	if page.Outcome != api.WorkObservationOutcomeChanged || page.Snapshot == nil {
		return TransferObservation{State: page.Outcome.String()}, page.Next, nil
	}
	return snapshotObservation(page.Snapshot), page.Next, nil
}

func snapshotObservation(snapshot *api.OperationSnapshot) TransferObservation {
	observation := TransferObservation{State: snapshot.State.String(), Done: snapshot.Progress.Done, Total: snapshot.Progress.Total, Operation: snapshot.Receipt.OperationID}
	if snapshot.Failure != nil {
		observation.Failure = snapshot.Failure.Classification.String() + ": " + snapshot.Failure.Message
		observation.Cause = string(snapshot.Failure.Cause)
	}
	return observation
}

// transferCanceller is the optional explicit cancellation of a public job.
type transferCanceller interface {
	Cancel(context.Context, WorkIdentity) error
}

// Cancel asks the public job service to cancel the exact saved request.
// Requested records intent; the job service owns what happens to the bytes.
func (t PublicTransfer) Cancel(ctx context.Context, work WorkIdentity) error {
	if isLocalPackageWork(work) {
		return nil
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.Binding)
	if err != nil {
		return err
	}
	result, err := jobs.CancelWork(ctx, api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt})
	if err != nil {
		return err
	}
	switch result.Outcome {
	case api.CancellationOutcomeRequested, api.CancellationOutcomeAlreadyTerminal:
		return nil
	}
	return fmt.Errorf("download cancellation %s", result.Outcome)
}

// ResultLinker is a Transfer whose job service hard-links a completed result
// to a path on this machine (job CONTRACT.md JOB-A17). The model downloads
// use it, so the disk holds one file per download.
type ResultLinker interface {
	Link(ctx context.Context, work WorkIdentity, destination string) (api.LinkOutcome, error)
}

// Link asks the public job service to give the exact saved request's result
// a second name at destination. It never copies; a refusal is its outcome.
func (t PublicTransfer) Link(ctx context.Context, work WorkIdentity, destination string) (api.LinkOutcome, error) {
	if isLocalPackageWork(work) {
		return 0, errors.New("a local package is copied, never linked")
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.OperationsBinding)
	if err != nil {
		return 0, err
	}
	result, err := jobs.LinkResult(ctx, api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}, destination)
	if err != nil {
		return 0, err
	}
	return result.Outcome, nil
}

func (t PublicTransfer) Copy(ctx context.Context, work WorkIdentity, dst io.Writer) (int64, error) {
	if isLocalPackageWork(work) {
		return copyLocalPackage(ctx, work, dst)
	}
	jobs, err := t.machine().RestoreJobs(ctx, work.OperationsBinding)
	if err != nil {
		return 0, err
	}
	return jobs.CopyResult(ctx, api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}, dst)
}

// ErrDownloadsUnavailable marks the download service being unreachable or
// refusing to accept a package's download: the Setup page states it as
// "Downloads are unavailable. Check the internet connection." A refused pin
// or a conflicting job identity is no such refusal and stays unmarked.
var ErrDownloadsUnavailable = errors.New("downloads are unavailable")

// ErrNotPublished is a pinned release download that its host answered as not
// found: the release that pins it has not published the asset yet.
var ErrNotPublished = errors.New("the release has not published this download yet")

// unavailable marks err, a transport failure or an admission refusal of the
// download service, ErrDownloadsUnavailable.
func unavailable(err error) error {
	return fmt.Errorf("%w: %w", ErrDownloadsUnavailable, err)
}
