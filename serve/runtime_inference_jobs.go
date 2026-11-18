package main

import (
	"context"
	"errors"
	"slices"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	download "github.com/openabstractions/abstraction-download/go"
	inference "github.com/openabstractions/abstraction-inference/go"
	job "github.com/openabstractions/abstraction-job/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// runtimeInferenceJobExecutor adds kind inference to the already recorded job
// execution profile. Every existing kind delegates byte-for-byte to base, so
// reopening a mature download root retains its preparation and result behavior.
type runtimeInferenceJobExecutor struct {
	base          acceptanceprovider.Executor
	inference     *inference.JobExecution
	content       *runtimeContent
	legacyResolve inference.JobSubjectResolver
}

func composeInferenceJobs(base acceptanceprovider.Executor, runtime *runtimeInference, credentials *runtimeCredentials, report func(error)) acceptanceprovider.Executor {
	if base == nil || runtime == nil || credentials == nil {
		return base
	}
	resolve := func(_ context.Context, scope, credential string) (inference.Subject, inference.ContentOutcome) {
		var subject cwire.Subject
		var err error
		if credential == "" {
			subject, err = credentials.localScopeSubject(scope)
		} else {
			subject, err = credentials.scopeSubject(scope, credential)
		}
		if err == nil {
			return inference.Subject{Account: subject.Account, Program: subject.Program}, inference.ContentResolved
		}
		var refusal *download.CredentialError
		if errors.As(err, &refusal) && refusal.Outcome == cwire.ApplyOutcomeUnavailable.String() {
			return inference.Subject{}, inference.ContentUnavailable
		}
		return inference.Subject{}, inference.ContentForbidden
	}
	execution := inference.NewJobExecution(runtime.provider, resolve, report)
	// A bound submission refused for want of a grant names the first-use
	// questions its admission raised that are still pending, so the
	// submitter's client waits for the person's answer and submits again
	// (INF-W11). The asks composition assigns the lookup after this one.
	execution.SetPendingQuestions(credentials.runtimeRights.pendingJobQuestions)
	// A job that has not ended holds the edit input or first frame it names
	// (INF-V4, STO-T7).
	runtime.content.addInputHolder(execution.NamedInputs)
	return &runtimeInferenceJobExecutor{base: base, inference: execution, content: runtime.content, legacyResolve: resolve}
}

// pendingJobQuestions is inference.JobPendingQuestions: which of the
// first-use questions a refused job admission gathered are still pending
// about the submitter's own program (INF-W11).
func (r *runtimeRights) pendingJobQuestions(ctx context.Context, s inference.Subject, ids []string) ([]string, error) {
	subject := rwire.Subject{Account: s.Account, Program: s.Program}
	if r != nil && r.pendingQuestionsContext != nil {
		return r.pendingQuestionsContext(ctx, subject, ids)
	}
	if r == nil || r.pendingQuestions == nil {
		return nil, nil
	}
	return r.pendingQuestions(subject, ids)
}

func (e *runtimeInferenceJobExecutor) Profile() string { return e.base.Profile() }

func (e *runtimeInferenceJobExecutor) Prepare(id, kind string, spec []byte) ([]byte, error) {
	if kind == inference.InferenceJobKind {
		return e.inference.Prepare(id, kind, spec)
	}
	return e.base.Prepare(id, kind, spec)
}

func (e *runtimeInferenceJobExecutor) PrepareScoped(scope, id, kind string, spec []byte, required []string) ([]byte, []string, error) {
	if kind == inference.InferenceJobKind {
		return e.inference.PrepareScoped(scope, id, kind, spec, required)
	}
	if scoped, ok := e.base.(acceptanceprovider.ScopedPreparer); ok {
		return scoped.PrepareScoped(scope, id, kind, spec, required)
	}
	prepared, err := e.base.Prepare(id, kind, spec)
	return prepared, nil, err
}

// PrepareSubjectScoped keeps a native submitter's peer for the inference
// job's decisions (inference.JobExecution.PrepareForPeer); a remote binding
// and a binding rebuilt from a journal carry none.
func (e *runtimeInferenceJobExecutor) PrepareSubjectScoped(binding acceptanceprovider.Binding, id, kind string, spec []byte, required []string) ([]byte, []string, error) {
	if kind == inference.InferenceJobKind {
		return e.inference.PrepareForPeer(binding.Scope, id, kind, spec, required, binding.Peer)
	}
	if scoped, ok := e.base.(acceptanceprovider.SubjectScopedPreparer); ok {
		return scoped.PrepareSubjectScoped(binding, id, kind, spec, required)
	}
	return e.PrepareScoped(binding.Scope, id, kind, spec, required)
}

func (e *runtimeInferenceJobExecutor) PrepareWithGuarantees(id, kind string, spec []byte, required []string) ([]byte, []string, error) {
	if kind == inference.InferenceJobKind {
		return e.inference.PrepareWithGuarantees(id, kind, spec, required)
	}
	if guaranteed, ok := e.base.(acceptanceprovider.GuaranteedExecutor); ok {
		return guaranteed.PrepareWithGuarantees(id, kind, spec, required)
	}
	prepared, err := e.base.Prepare(id, kind, spec)
	return prepared, nil, err
}

// PrepareLegacy preserves the distinct migration origin. Falling back to the
// current preparer would reinterpret an old sink record and fail recovery.
func (e *runtimeInferenceJobExecutor) PrepareLegacy(id, kind string, spec []byte, required []string) ([]byte, []string, error) {
	if legacy, ok := e.base.(acceptanceprovider.LegacyPreparer); ok {
		return legacy.PrepareLegacy(id, kind, spec, required)
	}
	return nil, nil, errors.New("legacy preparation unavailable")
}

func appendDistinct(values []string, more ...string) []string {
	for _, value := range more {
		if value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

func (e *runtimeInferenceJobExecutor) ExecutionGuarantees() []string {
	var values []string
	if guaranteed, ok := e.base.(acceptanceprovider.GuaranteedExecutor); ok {
		values = append(values, guaranteed.ExecutionGuarantees()...)
	}
	return appendDistinct(values, e.inference.ExecutionGuarantees()...)
}

func (e *runtimeInferenceJobExecutor) RecoveryGuarantees() []string {
	var values []string
	if recoverable, ok := e.base.(acceptanceprovider.RecoverableExecutor); ok {
		values = append(values, recoverable.RecoveryGuarantees()...)
	}
	return appendDistinct(values, e.inference.RecoveryGuarantees()...)
}

func (e *runtimeInferenceJobExecutor) CheckAdmission(ctx context.Context, scope, kind string, spec []byte, required []string) (api.AcceptanceOutcome, string) {
	if kind == inference.InferenceJobKind {
		return e.inference.CheckAdmission(ctx, scope, kind, spec, required)
	}
	if checker, ok := e.base.(acceptanceprovider.AdmissionChecker); ok {
		return checker.CheckAdmission(ctx, scope, kind, spec, required)
	}
	return api.AcceptanceOutcomeAccepted, ""
}

func (e *runtimeInferenceJobExecutor) CheckSubjectAdmission(ctx context.Context, binding acceptanceprovider.Binding, kind string, spec []byte, required []string) (api.AcceptanceOutcome, string) {
	if binding.Subject == nil {
		return api.AcceptanceOutcomeUnavailable, "caller:unavailable"
	}
	if kind == inference.InferenceJobKind {
		return e.inference.CheckAdmissionForSubject(ctx, binding.Scope, kind, spec, required, inference.Subject{Account: binding.Subject.Account, Program: binding.Subject.Program}, binding.Peer)
	}
	if checker, ok := e.base.(acceptanceprovider.SubjectAdmissionChecker); ok {
		return checker.CheckSubjectAdmission(ctx, binding, kind, spec, required)
	}
	return e.CheckAdmission(ctx, binding.Scope, kind, spec, required)
}

var _ acceptanceprovider.QuestionAdmissionChecker = (*runtimeInferenceJobExecutor)(nil)

// AdmissionQuestions is the kind owner's questions-only admission for a
// submitter still waiting on its acceptance.submit question (job JOB-A16).
func (e *runtimeInferenceJobExecutor) AdmissionQuestions(ctx context.Context, binding acceptanceprovider.Binding, kind string, spec []byte, required []string) []string {
	if binding.Subject == nil {
		return nil
	}
	if kind == inference.InferenceJobKind {
		return e.inference.AdmissionQuestionsForSubject(ctx, binding.Scope, kind, spec, required, inference.Subject{Account: binding.Subject.Account, Program: binding.Subject.Program}, binding.Peer)
	}
	if checker, ok := e.base.(acceptanceprovider.QuestionAdmissionChecker); ok {
		return checker.AdmissionQuestions(ctx, binding, kind, spec, required)
	}
	return nil
}

func (e *runtimeInferenceJobExecutor) Serve(ctx context.Context, store job.Store) error {
	return serveInferenceWorkers(ctx,
		func(ctx context.Context) error { return e.base.Serve(ctx, store) },
		func(ctx context.Context) error { return e.serveWithRetention(ctx, store) },
	)
}

func (e *runtimeInferenceJobExecutor) ServeWithSubjectLookup(ctx context.Context, store job.Store, lookup acceptanceprovider.SubjectLookup) error {
	return e.serveWithLookups(ctx, store, lookup, nil)
}

func (e *runtimeInferenceJobExecutor) ServeWithMigrationLookup(ctx context.Context, store job.Store, lookup acceptanceprovider.SubjectLookup, migration acceptanceprovider.MigrationLookup) error {
	return e.serveWithLookups(ctx, store, lookup, migration)
}

func (e *runtimeInferenceJobExecutor) serveWithLookups(ctx context.Context, store job.Store, lookup acceptanceprovider.SubjectLookup, migration acceptanceprovider.MigrationLookup) error {
	e.inference.SetOperationSubjectResolver(func(ctx context.Context, operationID, scope, credential string) (inference.Subject, inference.ContentOutcome) {
		subject, found, err := lookup(operationID, scope)
		if err != nil || !found {
			return inference.Subject{}, inference.ContentUnavailable
		}
		if subject == nil {
			return e.legacyResolve(ctx, scope, credential)
		}
		return inference.Subject{Account: subject.Account, Program: subject.Program}, inference.ContentResolved
	})
	return serveInferenceWorkers(ctx,
		func(ctx context.Context) error {
			if base, ok := e.base.(acceptanceprovider.MigrationServingExecutor); ok && migration != nil {
				return base.ServeWithMigrationLookup(ctx, store, lookup, migration)
			}
			if base, ok := e.base.(acceptanceprovider.SubjectServingExecutor); ok {
				return base.ServeWithSubjectLookup(ctx, store, lookup)
			}
			return e.base.Serve(ctx, store)
		},
		func(ctx context.Context) error { return e.serveWithRetention(ctx, store) },
	)
}

// serveWithRetention uses the existing job store's shared change source.
// Notifying retention reads no job records until a content hold needs review.
func (e *runtimeInferenceJobExecutor) serveWithRetention(ctx context.Context, store job.Store) error {
	if e.content == nil {
		return e.inference.Serve(ctx, store)
	}
	ctx, cancel := context.WithCancel(ctx)
	changes := job.WatchChanges(store)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case _, open := <-changes.Changes():
				if !open {
					return
				}
				e.content.retentionChanged(contentHolderChanged)
			}
		}
	}()
	defer func() {
		cancel()
		<-done
		if err := changes.Close(); err != nil {
			e.content.reportErr(err)
		}
	}()
	return e.inference.Serve(ctx, store)
}

func serveInferenceWorkers(ctx context.Context, workers ...func(context.Context) error) error {
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errorsOut := make(chan error, 2)
	for _, worker := range workers {
		worker := worker
		go func() { errorsOut <- worker(workerCtx) }()
	}
	first := <-errorsOut
	cancel()
	for range workers[1:] {
		<-errorsOut
	}
	if ctx.Err() != nil {
		return nil
	}
	if first == nil {
		return errors.New("runtime job executor stopped")
	}
	return first
}

func (e *runtimeInferenceJobExecutor) DeriveLabel(kind string, spec []byte) string {
	if kind == inference.InferenceJobKind {
		return "Inference"
	}
	if labels, ok := e.base.(acceptanceprovider.LabelDeriver); ok {
		return labels.DeriveLabel(kind, spec)
	}
	return ""
}

// SubmitExtensions forwards the record extensions the base kind declares
// settable at submission (abstraction-job JOB-A20). Inference declares none.
func (e *runtimeInferenceJobExecutor) SubmitExtensions(kind string) []string {
	if kind == inference.InferenceJobKind {
		return nil
	}
	if declarer, ok := e.base.(acceptanceprovider.ExtensionDeclarer); ok {
		return declarer.SubmitExtensions(kind)
	}
	return nil
}

// HonoursPause forwards the base kind's pause declaration (abstraction-job
// JOB-A21). Inference declares none, and the job operator records no pause
// on its jobs.
func (e *runtimeInferenceJobExecutor) HonoursPause(kind string) bool {
	if kind == inference.InferenceJobKind {
		return false
	}
	h, ok := e.base.(acceptanceprovider.PauseHonourer)
	return ok && h.HonoursPause(kind)
}

// KindOperatorContract and KindOperatorService serve the download
// operator of the executor this one composes (DL-O1).
func (e *runtimeInferenceJobExecutor) KindOperatorContract() string {
	if server, ok := e.base.(acceptanceprovider.KindOperatorServer); ok {
		return server.KindOperatorContract()
	}
	return ""
}

func (e *runtimeInferenceJobExecutor) KindOperatorService(view *acceptanceprovider.KindView) api.ServedService {
	if server, ok := e.base.(acceptanceprovider.KindOperatorServer); ok {
		return server.KindOperatorService(view)
	}
	return nil
}

func (e *runtimeInferenceJobExecutor) OperationWaiting(record *job.Record) string {
	if record.Kind == inference.InferenceJobKind {
		return e.inference.OperationWaiting(record)
	}
	if waiting, ok := e.base.(acceptanceprovider.WaitingReporter); ok {
		return waiting.OperationWaiting(record)
	}
	return ""
}

// RefusedByRights asks the kind's own executor whether a failed record
// ended only for a refused rights decision (abstraction-job JOB-A19).
func (e *runtimeInferenceJobExecutor) RefusedByRights(record *job.Record) bool {
	if record.Kind == inference.InferenceJobKind {
		return e.inference.RefusedByRights(record)
	}
	if reporter, ok := e.base.(acceptanceprovider.RightsRefusalReporter); ok {
		return reporter.RefusedByRights(record)
	}
	return false
}

func (e *runtimeInferenceJobExecutor) OperationFailure(record *job.Record) *api.WorkFailure {
	if record.Kind == inference.InferenceJobKind {
		return e.inference.OperationFailure(record)
	}
	if failures, ok := e.base.(acceptanceprovider.FailureReporter); ok {
		return failures.OperationFailure(record)
	}
	return nil
}

func (e *runtimeInferenceJobExecutor) ResultRetentionMs() int64 {
	retention := e.inference.ResultRetentionMs()
	if retained, ok := e.base.(acceptanceprovider.ResultRetainer); ok && retained.ResultRetentionMs() > retention {
		retention = retained.ResultRetentionMs()
	}
	return retention
}

// OperationResultName names the base kind's result file for a hard link
// (job CONTRACT.md JOB-A17). An inference job's result document is no file
// to link, and a base without names links nothing.
func (e *runtimeInferenceJobExecutor) OperationResultName(record *job.Record) (string, error) {
	if record.Kind == inference.InferenceJobKind {
		return "", acceptanceprovider.ErrResultNotNamed
	}
	if namer, ok := e.base.(acceptanceprovider.ResultNamer); ok {
		return namer.OperationResultName(record)
	}
	return "", acceptanceprovider.ErrResultNotNamed
}

// OperationTmpNames names the base kind's service-allocated result and
// partial files for temporary collection. An inference job allocates no such
// file, and a base without names has nothing collected.
func (e *runtimeInferenceJobExecutor) OperationTmpNames(record *job.Record) (string, string, error) {
	if record == nil || record.Kind == inference.InferenceJobKind {
		return "", "", acceptanceprovider.ErrResultNotNamed
	}
	if namer, ok := e.base.(acceptanceprovider.TmpNamer); ok {
		return namer.OperationTmpNames(record)
	}
	return "", "", acceptanceprovider.ErrResultNotNamed
}

func (e *runtimeInferenceJobExecutor) ReadOperationResult(root string, record *job.Record, offset, maxBytes int64) ([]byte, int64, error) {
	if record.Kind == inference.InferenceJobKind {
		return e.inference.ReadOperationResult(root, record, offset, maxBytes)
	}
	if reader, ok := e.base.(acceptanceprovider.ResultReader); ok {
		return reader.ReadOperationResult(root, record, offset, maxBytes)
	}
	return nil, 0, acceptanceprovider.ErrResultLost
}
