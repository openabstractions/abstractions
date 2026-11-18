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
	"slices"
	"strings"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/abstraction/job/recipes"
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
	// LocalOnly keeps coding-model results on this PC for LinkResult.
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
	return t.reserveWork(ctx, key)
}

// reserveWork pins both job service bindings and the history epoch for key.
func (t PublicTransfer) reserveWork(ctx context.Context, key string) (WorkIdentity, error) {
	machine := t.machine()
	need := client.Requirements{Guarantees: api.AdmissionGuarantees}
	if t.LocalOnly {
		need.Scope = client.ScopeLocal
	}
	acceptance, err := machine.ResolveService(ctx, client.JobAcceptanceContract, need)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	window, err := api.NewRecoverableAcceptanceClient(acceptance.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	operations, err := machine.ResolveService(ctx, client.JobOperationsContract, need)
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	other, err := api.NewRecoverableAcceptanceClient(operations.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		return WorkIdentity{}, unavailable(err)
	}
	if window.HistoryEpoch != other.HistoryEpoch || window.LogicalOwner != other.LogicalOwner {
		return WorkIdentity{}, errors.New("download acceptance and operations resolve to different histories")
	}
	work := WorkIdentity{Key: key, HistoryEpoch: window.HistoryEpoch,
		Binding: savedJobBinding(acceptance, need.Guarantees, window), OperationsBinding: savedJobBinding(operations, need.Guarantees, other)}
	return work, nil
}

// JobBinding is a job service binding the journal saves, in the JSON form
// every journal has saved since 0.9.0.
type JobBinding struct {
	Provider           string   `json:"provider"`
	Contract           string   `json:"contract"`
	Endpoint           string   `json:"endpoint"`
	LogicalOwner       string   `json:"logical_owner"`
	RequiredGuarantees []string `json:"required_guarantees,omitempty"`
	ResultRetentionMs  int64    `json:"result_retention_ms,omitempty"`
}

// savedJobBinding is the journal's record of a job binding resolved with the
// required guarantees, and of the history window the work's epoch came from.
func savedJobBinding(b client.Binding, required []string, window api.HistoryWindow) JobBinding {
	ref := b.Reference()
	return JobBinding{Provider: ref.Provider, Contract: ref.Contract, Endpoint: ref.Endpoint, LogicalOwner: window.LogicalOwner,
		RequiredGuarantees: slices.Clone(required), ResultRetentionMs: window.ResultRetentionMs}
}

// ErrJobOwnerChanged marks saved work whose job service now answers for
// another logical owner, as after a reinstall that started a new job history.
// The saved job is neither submitted again nor reconciled there: a
// reconcile would seal it as not accepted, and the next attempt would
// download the file a second time while the saved job runs on unseen.
var ErrJobOwnerChanged = errors.New("downloads are now kept for another installation of OpenAbstractions")

// restore binds the job service saved for work again under the
// installation's identity, without asking the resolver, and refuses one
// whose logical owner is no longer the saved one.
func (t PublicTransfer) restore(ctx context.Context, work WorkIdentity, saved JobBinding) (client.Binding, error) {
	binding, err := t.machine().RestoreBinding(ctx, saved.Contract, client.ServiceReference{Provider: saved.Provider, Capability: "abstraction.job",
		Contract: saved.Contract, Guarantees: slices.Clone(saved.RequiredGuarantees), Scope: client.ScopeLocal, Transport: resolution.LocalTransport,
		Endpoint: saved.Endpoint})
	if err != nil {
		return client.Binding{}, err
	}
	window, err := api.NewRecoverableAcceptanceClient(binding.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		return client.Binding{}, err
	}
	if window.LogicalOwner != saved.LogicalOwner {
		return client.Binding{}, fmt.Errorf("%w: download %s was started for %q and downloads are now kept for %q; that download goes on there, and Setup starts no second one",
			ErrJobOwnerChanged, work.Key, saved.LogicalOwner, window.LogicalOwner)
	}
	return binding, nil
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
	jobs, err := t.restore(ctx, work, work.Binding)
	if err != nil {
		return unavailable(err)
	}
	acceptance := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx)
	result, err := acceptance.Submit(submission)
	if err != nil {
		// A lost reply is not a failed submission. Reconcile the exact saved
		// identity; the caller keeps it in the journal if this remains unknown.
		result, err = acceptance.Reconcile(submission.Identity)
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
	jobs, err := t.restore(ctx, works[0], works[0].Binding)
	if err != nil {
		return unavailable(err)
	}
	result, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).SubmitSet(set)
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
	jobs, err := t.restore(ctx, work, work.OperationsBinding)
	if err != nil {
		return TransferObservation{}, err
	}
	result, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ObserveWork(api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt})
	if err != nil {
		return TransferObservation{}, err
	}
	if result.Outcome != api.ObservationOutcomeObserved || result.Snapshot == nil {
		return TransferObservation{State: result.Outcome.String()}, nil
	}
	return snapshotObservation(result.Snapshot), nil
}

// followCallMargin is the time one runtime call takes to come back beyond
// the wait it declares, on a busy machine. Tests shorten it.
var followCallMargin = 10 * time.Second

// Follow reads the exact saved request through the public FollowWork, which
// answers when the job's state or progress changes or the wait ends.
func (t PublicTransfer) Follow(ctx context.Context, work WorkIdentity, after string, waitMS int64) (TransferObservation, string, error) {
	if isLocalPackageWork(work) {
		return observeLocalPackage(work), "", nil
	}
	// One follow read ends when the runtime held it for its wait and one
	// call more. The generated clients fill no limit of their own; a
	// runtime that took the read and never answers ends it, and Setup's
	// follow reads again. The caller's earlier deadline ends it first.
	ctx, done := context.WithTimeout(ctx, time.Duration(max(waitMS, 0))*time.Millisecond+followCallMargin)
	defer done()
	jobs, err := t.restore(ctx, work, work.OperationsBinding)
	if err != nil {
		return TransferObservation{}, "", err
	}
	page, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).FollowWork(api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}, after, waitMS)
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
	jobs, err := t.restore(ctx, work, work.Binding)
	if err != nil {
		return err
	}
	result, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).CancelWork(api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt})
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
	jobs, err := t.restore(ctx, work, work.OperationsBinding)
	if err != nil {
		return 0, err
	}
	result, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).LinkResult(api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}, destination)
	if err != nil {
		return 0, err
	}
	return result.Outcome, nil
}

func (t PublicTransfer) Copy(ctx context.Context, work WorkIdentity, dst io.Writer) (int64, error) {
	if isLocalPackageWork(work) {
		return copyLocalPackage(ctx, work, dst)
	}
	jobs, err := t.restore(ctx, work, work.OperationsBinding)
	if err != nil {
		return 0, err
	}
	// The copy's many reads reuse verified connections to the runtime.
	transport := jobs.Transport()
	transport.Sessions = true
	copied, err := recipes.CopyResult(ctx, transport, recipes.CopyResultInput{Identity: api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt},
		Destination: dst, Owner: work.OperationsBinding.LogicalOwner, Parallel: 16})
	return copied.Written, err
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
// download service, ErrDownloadsUnavailable. A saved job whose owner changed
// stays that error: the downloads are available, and the job runs elsewhere.
func unavailable(err error) error {
	if errors.Is(err, ErrJobOwnerChanged) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrDownloadsUnavailable, err)
}
