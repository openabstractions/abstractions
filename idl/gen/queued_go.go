package main

import (
	"fmt"
	"go/format"
	"path/filepath"
	"strconv"
	"strings"
)

// The Go queued client (L2b): go/async.go holds Sink and AsyncSink, the
// bounded queue with its delivery goroutine, rebind, backoff and gap record;
// go/slog_bridge.go holds Handler, the log/slog handler over a Sink;
// go/resolved.go holds the lazy binding through the facade Machine and the
// adopted sink every facade handler writes through; and go/native.go holds
// LOG-S15's native fallback. They land in the Go facade package beside the
// definition (go/, package logging) and write the definition's generated wire
// record (ruling 2026-11-24 generated-only-2, 5). Every bound, backoff,
// timeout, the jitter, the gap message, the recheck interval and the levels
// are the definition's constants.

func init() {
	queuedEmitters["go"] = queuedEmitter{files: []queuedFile{
		{path: "go/async.go", emit: goQueuedAsync},
		{path: "go/slog_bridge.go", emit: goQueuedSlog},
		{path: "go/resolved.go", emit: goQueuedResolved},
		{path: "go/native.go", emit: goQueuedNative},
	}}
}

// goQueuedNames are the template's tokens and the definition's Go spellings
// that replace them: the wire package, the record type, its write method and
// fields, and the queued constants.
func goQueuedNames(def *Definition, q queuedClient) (*strings.Replacer, error) {
	// The queued client is written against the definition's Go binding, so the
	// run reads the definition beside the module.
	module, err := goModule(filepath.Join(filepath.Dir(adoptDefinitionPath), "go"))
	if err != nil {
		return nil, err
	}
	path, _ := namespacedOutput(backends[0], def.Namespaces, "")
	wire := module + "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "go/")
	pairs := []string{
		"{{wire}}", wire,
		"{{Record}}", "wire." + goName(q.Record.Name),
		"{{Write}}", goName(q.Method.Name),
		"{{contract}}", strconv.Quote(q.Service.WireName),
		"{{Client}}", goName(q.Service.Name) + "Client",
	}
	fields := map[string]bool{}
	var identity *Field
	for i, f := range q.Record.Fields {
		fields[f.Name] = true
		if f.Name == "identity" {
			identity = &q.Record.Fields[i]
		}
	}
	// The writer's hop-0 claim is the element of the record's identity list
	// (LOG-I1, LOG-I2).
	if identity == nil || def.Struct(listElement(identity.Type)) == nil {
		return nil, fmt.Errorf("the Go queued client's record %s needs identity as a list of a struct", q.Record.Name)
	}
	attestation := def.Struct(listElement(identity.Type))
	pairs = append(pairs, "{{Attestation}}", "wire."+goName(attestation.Name))
	have := map[string]bool{}
	for _, f := range attestation.Fields {
		have[f.Name] = true
	}
	for _, name := range queuedAttestationFields {
		if !have[name] {
			return nil, fmt.Errorf("the Go queued client's attestation %s needs a field %s", attestation.Name, name)
		}
		pairs = append(pairs, "{{a."+name+"}}", goName(name))
	}
	// The record's schema field states its one value (LOG-R2).
	for _, f := range q.Record.Fields {
		if f.Name == "schema" {
			schema, err := strconv.ParseInt(f.Ann["equals"], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("the Go queued client's record %s needs schema with an integer equals; it has %q", q.Record.Name, f.Ann["equals"])
			}
			pairs = append(pairs, "{{schema}}", strconv.FormatInt(schema, 10))
		}
	}
	for _, name := range append(append([]string{}, queuedRecordFields...), "job") {
		if !fields[name] {
			return nil, fmt.Errorf("the Go queued client's record %s needs a field %s", q.Record.Name, name)
		}
		pairs = append(pairs, "{{."+name+"}}", goName(name))
	}
	for _, name := range queuedConstantNames {
		pairs = append(pairs, "{{"+name+"}}", goName(name))
	}
	capacity := q.Constants["default_async_capacity"]
	if capacity <= 0 {
		return nil, fmt.Errorf("default_async_capacity is %d; a queue holds at least one record", capacity)
	}
	// A whole percent below one hundred is the two decimal places of the
	// fraction BackoffJitter publishes, an untyped constant as before.
	jitter := q.Constants["writer_backoff_jitter_percent"]
	if jitter < 0 || len(strconv.FormatInt(jitter, 10)) > len("99") {
		return nil, fmt.Errorf("writer_backoff_jitter_percent is %d; the Go queued client takes a whole percent below one hundred", jitter)
	}
	pairs = append(pairs,
		"{{capacity}}", strconv.FormatInt(capacity, 10),
		"{{jitter}}", fmt.Sprintf("0.%02d", jitter),
		"{{truncated}}", strconv.Quote(queuedTruncated))
	return strings.NewReplacer(pairs...), nil
}

func goQueuedEmit(def *Definition, q queuedClient, template string) (string, error) {
	names, err := goQueuedNames(def, q)
	if err != nil {
		return "", err
	}
	source, err := format.Source([]byte(names.Replace(template)))
	if err != nil {
		return "", fmt.Errorf("the Go queued client does not format: %w", err)
	}
	return string(source), nil
}

func goQueuedAsync(def *Definition, q queuedClient) (string, error) {
	return goQueuedEmit(def, q, goQueuedAsyncTemplate)
}

func goQueuedSlog(def *Definition, q queuedClient) (string, error) {
	return goQueuedEmit(def, q, goQueuedSlogTemplate)
}

func goQueuedResolved(def *Definition, q queuedClient) (string, error) {
	return goQueuedEmit(def, q, goQueuedResolvedTemplate)
}

func goQueuedNative(def *Definition, q queuedClient) (string, error) {
	return goQueuedEmit(def, q, goQueuedNativeTemplate)
}

const goQueuedAsyncTemplate = `package logging

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "{{wire}}"
)

// A Sink is somewhere records go: an AsyncSink's inner delivery, or the
// handler's own. The generated *wire.SinkClient is one.
type Sink interface {
	{{Write}}(record {{Record}}) error
}

// ErrQueueFull is returned by AsyncSink.{{Write}} when the queue is full. The
// record is dropped and counted; nothing blocks the caller.
var ErrQueueFull = errors.New("logging: asynchronous sink queue full; record dropped")

// ErrSinkClosed is returned by AsyncSink.{{Write}} after Close began.
var ErrSinkClosed = errors.New("logging: asynchronous sink closed")

// ErrCloseDeadline is returned by AsyncSink.Close when queued records were still
// undelivered at the caller's deadline.
var ErrCloseDeadline = errors.New("logging: asynchronous sink close deadline reached")

// ErrWriteTimeout marks a delivery that did not return within
// AsyncOptions.WriteTimeout, or that waited that long for an earlier timed-out
// delivery to return.
var ErrWriteTimeout = errors.New("logging: asynchronous sink delivery exceeded its write timeout")

const (
	// DefaultAsyncCapacity is the queue bound when AsyncOptions.Capacity is zero.
	DefaultAsyncCapacity = {{capacity}}
	// DefaultWriteTimeout bounds each delivery when AsyncOptions.WriteTimeout is zero.
	DefaultWriteTimeout = time.Duration(wire.{{default_write_timeout_ms}}) * time.Millisecond
	// DefaultInitialBackoff is the wait before the first retry [LOG-S12].
	DefaultInitialBackoff = time.Duration(wire.{{default_initial_backoff_ms}}) * time.Millisecond
	// DefaultMaxBackoff caps the doubling wait between retries [LOG-S12].
	DefaultMaxBackoff = time.Duration(wire.{{default_max_backoff_ms}}) * time.Millisecond
	// BackoffJitter varies each wait by up to this fraction either way: the
	// definition's {{writer_backoff_jitter_percent}} as a fraction.
	BackoffJitter = {{jitter}}
	// GapMessage is the message of the WARN record a recovery delivers [LOG-S13].
	GapMessage = wire.WriterGapMessage
	// Preserve the public untyped constants and require canonical-value equality.
	_ = uint(DefaultAsyncCapacity - wire.{{default_async_capacity}})
	_ = uint(wire.{{default_async_capacity}} - DefaultAsyncCapacity)
)

// Rebinder is a sink that can resolve its service again. AsyncSink calls
// Rebind after a failed delivery and before each retry.
type Rebinder interface {
	Rebind(ctx context.Context) error
}

// AsyncOptions configures NewAsyncSink. Callbacks run on the goroutine that
// observed the transition, outside the sink's lock, before the sink continues;
// they must not block. With none of the three callbacks set, the sink reports
// each transition as one line on standard error [LOG-S13].
type AsyncOptions struct {
	// Capacity is the number of records the queue holds, counting the record
	// being delivered; zero means DefaultAsyncCapacity.
	Capacity int
	// WriteTimeout bounds each delivery and each rebind; zero means
	// DefaultWriteTimeout, and a negative value leaves deliveries unbounded.
	//
	// A bounded delivery runs on a goroutine of its own. A delivery that has not
	// returned in time is cancelled (for an inner sink with {{Write}}Context) and is
	// a failed delivery with ErrWriteTimeout. An inner sink that ignores
	// cancellation keeps running: the next delivery waits for it within its own
	// timeout, so the inner sink is never called concurrently. A record whose
	// delivery timed out may still arrive, and its retry delivers it again.
	WriteTimeout time.Duration
	// InitialBackoff and MaxBackoff shape the wait between retries; zero means
	// DefaultInitialBackoff and DefaultMaxBackoff.
	InitialBackoff, MaxBackoff time.Duration
	// Program names the hop-0 claim of the gap record.
	Program string
	// Rebind resolves the service again. Nil uses the inner sink's Rebind when
	// it is a Rebinder, and otherwise retries the same inner sink.
	Rebind func(context.Context) error
	// OnOverflow runs on the first dropped record since the queue was last empty:
	// once per run of drops, however often the queue refills before it drains.
	OnOverflow func(AsyncCounts)
	// OnFailure runs when a delivery fails after the previous one succeeded,
	// once the first rebind attempt returned. The error is that rebind's error
	// when it failed, and the delivery's error otherwise.
	OnFailure func(error, AsyncCounts)
	// OnRecovery runs when a retry delivered the gap record.
	OnRecovery func(AsyncCounts)
}

// AsyncCounts is a snapshot of an AsyncSink [LOG-S13]. Every record handed to
// {{Write}} is exactly one of Dropped or Accepted; every accepted record ends as
// exactly one of Written, Native, Failed or Abandoned, or is still Queued.
// Native counts the records a native handler took while the machine offered
// no logging service [LOG-S15].
type AsyncCounts struct {
	Accepted, Dropped          uint64
	Written, Failed, Abandoned uint64
	Native                     uint64
	Queued                     int
	Failing                    bool
	LastError                  string
}

// AsyncSink delivers records to another Sink on one background goroutine, so a
// slow, stalled or restarting service costs the logging caller nothing
// [LOG-S12]. The queue is bounded: a full queue drops the newest record, counts
// it and returns ErrQueueFull. A failed delivery keeps its record at the head of
// the queue, rebinds, and retries with backoff until it is delivered or Close
// reaches its deadline. Records reach the inner sink in the order they were
// accepted, and go to no other sink.
type AsyncSink struct {
	inner  Sink
	opts   AsyncOptions
	rebind func(context.Context) error
	wake   chan struct{}
	done   chan struct{}
	stop   context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	ring        []{{Record}}
	head, size  int
	closed      bool
	overflowing bool
	since       time.Time // the current failure began, or the previous gap record's until while draining
	until       time.Time // the until of the latest gap record built
	lost        uint64    // dropped records no delivered gap record reported
	reported    uint64    // the dropped count the latest gap record carries
	draining    bool      // a recovery happened and the queue has not been empty since
	counts      AsyncCounts
}

// NewAsyncSink starts the delivery goroutine. Call Close to stop it.
func NewAsyncSink(inner Sink, opts AsyncOptions) *AsyncSink {
	if opts.Capacity <= 0 {
		opts.Capacity = int(wire.{{default_async_capacity}})
	}
	if opts.WriteTimeout == 0 {
		opts.WriteTimeout = DefaultWriteTimeout
	}
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = DefaultInitialBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = DefaultMaxBackoff
	}
	if opts.OnOverflow == nil && opts.OnFailure == nil && opts.OnRecovery == nil {
		opts.OnOverflow, opts.OnFailure, opts.OnRecovery = reportOverflow, reportFailure, reportRecovery
	}
	rebind := opts.Rebind
	if rebinder, ok := inner.(Rebinder); ok && rebind == nil {
		rebind = rebinder.Rebind
	}
	stop, cancel := context.WithCancel(context.Background())
	s := &AsyncSink{inner: inner, opts: opts, rebind: rebind, wake: make(chan struct{}, 1), done: make(chan struct{}),
		stop: stop, cancel: cancel, ring: make([]{{Record}}, opts.Capacity)}
	go s.run()
	return s
}

// {{Write}} enqueues without blocking. It returns ErrQueueFull when the record was
// dropped and ErrSinkClosed after Close began. A message longer than the
// definition's {{max_message_bytes}} is cut on a character boundary and the
// record marked {{truncated}} [LOG-R8].
func (s *AsyncSink) {{Write}}(r {{Record}}) error {
	r = cutMessage(r)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSinkClosed
	}
	if s.size < len(s.ring) {
		s.ring[(s.head+s.size)%len(s.ring)] = r
		s.size++
		s.counts.Accepted++
		s.mu.Unlock()
		s.signal()
		return nil
	}
	s.counts.Dropped++
	s.lost++
	first := !s.overflowing
	s.overflowing = true
	snapshot := s.snapshotLocked()
	s.mu.Unlock()
	if first && s.opts.OnOverflow != nil {
		s.opts.OnOverflow(snapshot)
	}
	return ErrQueueFull
}

// {{Write}}Context is {{Write}}: enqueueing never waits, so ctx has nothing to bound.
func (s *AsyncSink) {{Write}}Context(_ context.Context, r {{Record}}) error { return s.{{Write}}(r) }

// Counts returns a snapshot.
func (s *AsyncSink) Counts() AsyncCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *AsyncSink) snapshotLocked() AsyncCounts {
	c := s.counts
	c.Queued = s.size
	return c
}

func (s *AsyncSink) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Close stops accepting records, delivers and retries the queue until ctx is
// done, and returns the counts at that point. At the deadline it cancels the
// delivery or wait in progress, counts the record at the head as Failed and the
// records behind it as Abandoned, and returns ErrCloseDeadline with their number.
//
// With a bounded WriteTimeout, Close then waits for the delivery goroutine to
// account for every record, which never waits on the inner sink, and the counts
// are final. Without one, a delivery that ignores cancellation may still be in
// flight and in none of Written, Failed or Abandoned. Close is safe to call more
// than once.
func (s *AsyncSink) Close(ctx context.Context) (AsyncCounts, error) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.signal()
	select {
	case <-s.done:
		return s.Counts(), nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	remaining := s.size
	s.mu.Unlock()
	s.cancel()
	if s.opts.WriteTimeout > 0 {
		<-s.done
	}
	return s.Counts(), fmt.Errorf("%w: %d queued records undelivered: %v", ErrCloseDeadline, remaining, ctx.Err())
}

func (s *AsyncSink) run() {
	defer close(s.done)
	deliverAny := func(r {{Record}}) error { return s.deliver(s.stop, r) }
	if s.opts.WriteTimeout > 0 {
		bounded := &boundedDelivery{sink: s, attempts: make(chan attempt)}
		go bounded.loop()
		defer close(bounded.attempts)
		deliverAny = bounded.deliver
	}
	// A record the native handler took is delivered, and counted Native.
	native := false
	deliver := func(r {{Record}}) error {
		err := deliverAny(r)
		native = errors.Is(err, errDeliveredNative)
		if native {
			return nil
		}
		return err
	}
	for {
		if err := s.reportDrained(deliver); err != nil {
			if s.stop.Err() != nil || !s.retry(deliver, err) {
				s.giveUp()
				return
			}
			continue
		}
		r, ok := s.next()
		if !ok {
			return
		}
		err := deliver(r)
		if err == nil {
			s.mu.Lock()
			s.pop()
			if native {
				s.counts.Native++
			} else {
				s.counts.Written++
			}
			if !s.draining {
				s.lost = 0
			}
			s.mu.Unlock()
			continue
		}
		if undeliverable(err) {
			// No retry delivers this record: it is counted Failed and leaves the
			// queue, and the next record goes at once. No rebind runs, Failing
			// stays as it was and no transition is reported [LOG-S12].
			s.mu.Lock()
			s.pop()
			s.counts.Failed++
			s.counts.LastError = err.Error()
			s.mu.Unlock()
			continue
		}
		if s.stop.Err() != nil || !s.retry(deliver, err) {
			s.giveUp()
			return
		}
	}
}

// reportDrained ends a drain [LOG-S13]. The first time the queue is empty after
// a recovery, the records dropped after the recovery's gap record was built are
// reported by a later gap record, delivered here. It returns that delivery's
// error.
func (s *AsyncSink) reportDrained(deliver func({{Record}}) error) error {
	s.mu.Lock()
	if !s.draining || s.size > 0 {
		s.mu.Unlock()
		return nil
	}
	if s.lost == 0 {
		s.draining = false
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if err := deliver(s.gapRecord()); err != nil {
		return err
	}
	s.mu.Lock()
	s.lost -= s.reported
	s.since = s.until
	s.mu.Unlock()
	return nil
}

// next waits for a record at the head of the queue. It reports false once the
// sink is closed and empty, or stopped, abandoning what is still queued.
func (s *AsyncSink) next() ({{Record}}, bool) {
	for {
		s.mu.Lock()
		switch {
		case s.stop.Err() != nil:
			s.counts.Abandoned += uint64(s.size)
			s.clear()
			s.mu.Unlock()
			return {{Record}}{}, false
		case s.size > 0:
			r := s.ring[s.head]
			s.mu.Unlock()
			return r, true
		case s.closed:
			s.mu.Unlock()
			return {{Record}}{}, false
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-s.stop.Done():
		}
	}
}

// retry runs one failure: it rebinds, reports the failure, and retries with
// backoff until the gap record is delivered. It reports false when the sink was
// stopped first.
func (s *AsyncSink) retry(deliver func({{Record}}) error, cause error) bool {
	s.mu.Lock()
	s.counts.Failing = true
	s.counts.LastError = cause.Error()
	if !s.draining {
		s.since = time.Now()
	}
	s.mu.Unlock()
	if err := s.rebindOnce(); err != nil {
		cause = err
	}
	s.mu.Lock()
	s.counts.LastError = cause.Error()
	snapshot := s.snapshotLocked()
	s.mu.Unlock()
	if s.opts.OnFailure != nil {
		s.opts.OnFailure(cause, snapshot)
	}
	delay := s.opts.InitialBackoff
	for {
		timer := time.NewTimer(jittered(delay))
		select {
		case <-timer.C:
		case <-s.stop.Done():
			timer.Stop()
			return false
		}
		delay = min(2*delay, s.opts.MaxBackoff)
		err := s.rebindOnce()
		if err == nil {
			err = deliver(s.gapRecord())
		}
		if s.stop.Err() != nil {
			return false
		}
		if err != nil {
			s.mu.Lock()
			s.counts.LastError = err.Error()
			s.mu.Unlock()
			continue
		}
		s.mu.Lock()
		s.counts.Failing = false
		s.lost -= s.reported
		s.since = s.until
		s.draining = true
		snapshot := s.snapshotLocked()
		s.mu.Unlock()
		if s.opts.OnRecovery != nil {
			s.opts.OnRecovery(snapshot)
		}
		return true
	}
}

func (s *AsyncSink) rebindOnce() error {
	if s.rebind == nil {
		return nil
	}
	ctx, cancel := s.stop, context.CancelFunc(func() {})
	if s.opts.WriteTimeout > 0 {
		ctx, cancel = context.WithTimeout(s.stop, s.opts.WriteTimeout)
	}
	defer cancel()
	return s.rebind(ctx)
}

// gapRecord is the WARN record whose delivery is the recovery, or that reports
// the records dropped while the queue drained after one [LOG-S13].
func (s *AsyncSink) gapRecord() {{Record}} {
	s.mu.Lock()
	since, lost := s.since, s.lost
	until := time.Now()
	s.reported, s.until = lost, until
	s.mu.Unlock()
	return {{Record}}{
		{{.schema}}: {{schema}}, {{.time}}: wire.FormatTimestamp(until), {{.level}}: wire.{{level_warn}}, {{.msg}}: GapMessage,
		{{.identity}}: []{{Attestation}}{claim(s.opts.Program)},
		{{.attrs}}: map[string]string{
			"dropped": strconv.FormatUint(lost, 10),
			"since":   wire.FormatTimestamp(since),
			"until":   wire.FormatTimestamp(until),
		},
	}
}

// giveUp counts the head record Failed and the records behind it Abandoned.
func (s *AsyncSink) giveUp() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.size > 0 {
		s.pop()
		s.counts.Failed++
	}
	s.counts.Abandoned += uint64(s.size)
	s.clear()
}

func (s *AsyncSink) pop() {
	s.ring[s.head] = {{Record}}{}
	s.head = (s.head + 1) % len(s.ring)
	s.size--
	if s.size == 0 {
		s.overflowing = false
	}
}

func (s *AsyncSink) clear() {
	for s.size > 0 {
		s.pop()
	}
}

func (s *AsyncSink) deliver(ctx context.Context, r {{Record}}) error {
	if sink, ok := s.inner.(interface {
		{{Write}}Context(context.Context, {{Record}}) error
	}); ok {
		return sink.{{Write}}Context(ctx, r)
	}
	return s.inner.{{Write}}(r)
}

// undeliverable reports a delivery no retry can make: the record does not
// encode, or the transport refused it before sending because it exceeds a
// frame.
func undeliverable(err error) bool {
	var refused *wire.Refusal
	return errors.As(err, &refused) || errors.Is(err, listen.ErrFrameTooLarge)
}

// cutMessage cuts r's message to the definition's {{max_message_bytes}} on a
// character boundary, keeping its head, and marks the record {{truncated}}. The
// caller's attributes are copied, never changed.
func cutMessage(r {{Record}}) {{Record}} {
	limit := int(wire.{{max_message_bytes}})
	if len(r.{{.msg}}) <= limit {
		return r
	}
	for limit > 0 && !utf8.RuneStart(r.{{.msg}}[limit]) {
		limit--
	}
	r.{{.msg}} = r.{{.msg}}[:limit]
	attrs := make(map[string]string, len(r.{{.attrs}})+1)
	for k, v := range r.{{.attrs}} {
		attrs[k] = v
	}
	attrs[{{truncated}}] = "true"
	r.{{.attrs}} = attrs
	return r
}

// jittered varies d by up to BackoffJitter either way.
func jittered(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (1 - BackoffJitter + 2*BackoffJitter*rand.Float64()))
}

// failureClass names a failure on the default reporter's line: the resolution
// status, timeout, or write_failed.
func failureClass(err error) string {
	var refused *resolution.Error
	switch {
	case errors.As(err, &refused):
		return string(refused.Status)
	case errors.Is(err, ErrWriteTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "write_failed"
	}
}

// reportTo is the default reporter's stream, read at each report.
var reportTo = func() io.Writer { return os.Stderr }

func reportFailure(err error, c AsyncCounts) {
	//unchecked: default reporter with no return value to report a write failure through
	fmt.Fprintf(reportTo(), "abstraction.logging: service unreachable (%s); %d queued, %d dropped\n", failureClass(err), c.Queued, c.Dropped)
}

func reportOverflow(c AsyncCounts) {
	//unchecked: default reporter with no return value to report a write failure through
	fmt.Fprintf(reportTo(), "abstraction.logging: queue full, dropping newest records; %d queued, %d dropped\n", c.Queued, c.Dropped)
}

func reportRecovery(c AsyncCounts) {
	//unchecked: default reporter with no return value to report a write failure through
	fmt.Fprintf(reportTo(), "abstraction.logging: delivering again; %d dropped\n", c.Dropped)
}

type attempt struct {
	ctx    context.Context
	record {{Record}}
	result chan error
}

// boundedDelivery calls the inner sink on a goroutine of its own, so the
// delivery goroutine can stop waiting for a delivery that exceeds the write
// timeout. It hands the inner sink one record at a time.
type boundedDelivery struct {
	sink     *AsyncSink
	attempts chan attempt
	pending  chan error // the result of a timed-out delivery that has not returned
}

func (b *boundedDelivery) loop() {
	for a := range b.attempts {
		a.result <- b.sink.deliver(a.ctx, a.record)
	}
}

func (b *boundedDelivery) deliver(r {{Record}}) error {
	timeout := b.sink.opts.WriteTimeout
	ctx, cancel := context.WithTimeout(b.sink.stop, timeout)
	defer cancel()
	// A cancelled delivery returns a moment after its timeout, and the next
	// delivery's turn can come first. It waits for the earlier one within its
	// own timeout, so a sink that honours cancellation loses nothing to that race.
	if b.pending != nil {
		select {
		case <-b.pending:
			b.pending = nil
		case <-ctx.Done():
			if err := b.sink.stop.Err(); err != nil {
				return err
			}
			return fmt.Errorf("%w: an earlier delivery has not returned", ErrWriteTimeout)
		}
	}
	a := attempt{ctx: ctx, record: r, result: make(chan error, 1)}
	b.attempts <- a
	select {
	case err := <-a.result:
		return err
	case <-ctx.Done():
		b.pending = a.result
		if err := b.sink.stop.Err(); err != nil {
			return err
		}
		return fmt.Errorf("%w (%v)", ErrWriteTimeout, timeout)
	}
}
`

const goQueuedSlogTemplate = `package logging

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "{{wire}}"
)

// Handler adapts this package's Sink to log/slog.
//
// This is the entire Go integration, and its smallness is the point. An
// application does not learn a new logging API, does not change a call site, and
// does not take a dependency in its libraries. It changes where the default
// logger points:
//
//	h := logging.Default("modelget")
//	defer h.Close(context.Background())
//	slog.SetDefault(slog.New(h))
//
// Every slog.Info in the program and in every library it imports now lands in a
// sink that other processes and other machines can read. SLF4J earned adoption
// by being the thing you could add without rewriting anything; this copies that,
// and refuses to compete with slog itself.
type Handler struct {
	sink   Sink
	opts   Options
	attrs  map[string]string
	groups []string
}

type Options struct {
	// Program names the emitter in its hop-0 claim.
	Program string
	// Level is the minimum slog level written. Zero value is slog.LevelInfo.
	Level slog.Level
	// Job ties every record from this handler to a unit of work. Set it on a
	// handler derived per job rather than globally.
	Job string
	// Claim overrides the computed hop-0 attestation, for tests.
	Claim *{{Attestation}}
	// Machine is the service resolver a handler bound through the facade
	// (Default, NewDefaultHandler, Resolve) resolves {{contract}} through.
	// Nil is resolution.Discover(), the installed runtime. Other handlers ignore it.
	Machine resolution.ServiceResolver
	// OnFailure, OnRecovery and OnOverflow receive the transitions of a handler
	// bound through the facade (Default, NewDefaultHandler, Resolve); see
	// AsyncOptions. With none set, each transition is one line on standard
	// error. Other handlers ignore them.
	OnFailure  func(error, AsyncCounts)
	OnRecovery func(AsyncCounts)
	OnOverflow func(AsyncCounts)
	// Native receives the records of a handler bound through the facade while
	// the machine offers no logging service; see DefaultWithNative [LOG-S15].
	// Other handlers ignore it.
	Native slog.Handler
}

func NewHandler(sink Sink, opts *Options) *Handler {
	h := &Handler{sink: sink}
	if opts != nil {
		h.opts = *opts
	}
	return h
}

// Counts returns the delivery counts of a handler bound through the facade, or
// of a handler over an AsyncSink. Other handlers, and one not yet bound, report
// zero counts.
func (h *Handler) Counts() AsyncCounts {
	if queue := h.queue(); queue != nil {
		return queue.Counts()
	}
	return AsyncCounts{}
}

// Close drains the queue of a handler bound through the facade, or of a handler
// over an AsyncSink, until ctx is done, or for DefaultCloseTimeout when ctx has
// no deadline; see AsyncSink.Close. A facade handler
// that never bound tries to bind once more within ctx, or without a deadline
// until the runtime answers; when that fails it stops at once and returns the
// resolution error, with every queued record counted Failed [LOG-S11]. Handle
// stays fail-open under slog; Close is where the program sees the error. Other
// handlers have nothing to drain.
func (h *Handler) Close(ctx context.Context) (AsyncCounts, error) {
	if adopted, ok := h.sink.(*adoptedSink); ok {
		return adopted.close(ctx)
	}
	if _, ok := ctx.Deadline(); !ok {
		bounded, cancel := context.WithTimeout(ctx, DefaultCloseTimeout)
		defer cancel()
		ctx = bounded
	}
	if queue := h.queue(); queue != nil {
		return queue.Close(ctx)
	}
	return AsyncCounts{}, nil
}

func (h *Handler) queue() *AsyncSink {
	switch sink := h.sink.(type) {
	case *adoptedSink:
		return sink.async()
	case *AsyncSink:
		return sink
	}
	return nil
}

func (h *Handler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.opts.Level
}

// levelOf maps a slog level onto the definition's landmarks [LOG-R3, LOG-R4]:
// each of slog's landmarks becomes the definition's level of the same name,
// and a level between two keeps its distance above the lower one.
func levelOf(l slog.Level) int64 {
	switch {
	case l >= slog.LevelError:
		return wire.{{level_error}} + int64(l-slog.LevelError)
	case l >= slog.LevelWarn:
		return wire.{{level_warn}} + int64(l-slog.LevelWarn)
	case l >= slog.LevelInfo:
		return wire.{{level_info}} + int64(l-slog.LevelInfo)
	default:
		return wire.{{level_debug}} + int64(l-slog.LevelDebug)
	}
}

// claimSelf names the mechanism of a writer's claim about itself, and
// claimUnknown an identifier the writer does not establish (LOG-I1, LOG-I2).
const (
	claimSelf    = "self"
	claimUnknown = -1
)

// claim is the writer's own description of itself: hop 0, never verified,
// recorded because almost nothing is lying and when something is, the claim
// is the evidence.
func claim(program string) {{Attestation}} {
	host, err := os.Hostname()
	if err != nil {
		host = ""
	}
	return {{Attestation}}{
		{{a.by}}: claimSelf, {{a.verified}}: false, {{a.hop}}: 0, {{a.program}}: program, {{a.host}}: host,
		{{a.uid}}: claimUnknown, {{a.gid}}: claimUnknown, {{a.pid}}: int64(os.Getpid()),
	}
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	hop0 := claim(h.opts.Program)
	if h.opts.Claim != nil {
		hop0 = *h.opts.Claim
	}
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	rec := {{Record}}{
		{{.schema}}:   {{schema}},
		{{.time}}:     wire.FormatTimestamp(at),
		{{.level}}:    levelOf(r.Level),
		{{.msg}}:      r.Message,
		{{.identity}}: []{{Attestation}}{hop0},
		{{.job}}:      h.opts.Job,
	}

	// Attributes are flattened to strings because this record crosses a language
	// boundary. JSON numbers are how an int64 quietly becomes a float64, and a
	// log line that silently rounds a byte count is worse than one that quotes
	// it.
	attrs := make(map[string]string, len(h.attrs)+r.NumAttrs())
	for k, v := range h.attrs {
		attrs[k] = v
	}
	r.Attrs(func(a slog.Attr) bool {
		put(attrs, h.groups, a)
		return true
	})
	if len(attrs) > 0 {
		rec.{{.attrs}} = attrs
	}
	if sink, ok := h.sink.(interface {
		{{Write}}Context(context.Context, {{Record}}) error
	}); ok {
		return sink.{{Write}}Context(ctx, rec)
	}
	return h.sink.{{Write}}(rec)
}

func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	next := h.clone()
	for _, a := range as {
		put(next.attrs, next.groups, a)
	}
	return next
}

func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := h.clone()
	next.groups = append(next.groups, name)
	return next
}

func (h *Handler) clone() *Handler {
	attrs := make(map[string]string, len(h.attrs))
	for k, v := range h.attrs {
		attrs[k] = v
	}
	return &Handler{
		sink:   h.sink,
		opts:   h.opts,
		attrs:  attrs,
		groups: append([]string(nil), h.groups...),
	}
}

// put flattens one attribute, expanding groups into dotted keys. A nested map
// would be the obvious alternative, and it is the wrong one: the value of a
// shared sink is that ` + "`grep job=abc`" + ` works, and dotted keys keep every value on
// the line that mentions it. A slog.LogValuer is resolved first, as slog's
// own handlers do, so a value that logs itself as a group flattens like one.
func put(dst map[string]string, groups []string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	key := a.Key
	for i := len(groups) - 1; i >= 0; i-- {
		key = groups[i] + "." + key
	}
	if a.Value.Kind() == slog.KindGroup {
		for _, g := range a.Value.Group() {
			put(dst, append(groups, a.Key), g)
		}
		return
	}
	dst[key] = fmt.Sprint(a.Value.Any())
}

// compile-time proof this is usable wherever slog.Handler is expected
var _ slog.Handler = (*Handler)(nil)
`

const goQueuedResolvedTemplate = `package logging

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	facadewire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "{{wire}}"
)

// resolvedSink binds {{contract}} lazily through a facade Machine and writes
// each record to the bound client. Default discovery selects the installed
// runtime and starts it when it is stopped; the Machine remembers a failed
// start for every resolver it serves [LOG-S11, LOG-S12].
type resolvedSink struct {
	machine resolution.ServiceResolver
	mu      sync.Mutex
	bound   *wire.{{Client}}
	flight  *bindFlight // the resolution in progress
	// everBound is set by the first successful binding.
	everBound atomic.Bool
}

// bindFlight is one resolution. done closes when it returns; bound and err
// are its result.
type bindFlight struct {
	done  chan struct{}
	bound *wire.{{Client}}
	err   error
}

// newResolvedSink resolves through machine, or through resolution.Discover() when
// machine is nil.
func newResolvedSink(machine resolution.ServiceResolver) *resolvedSink {
	if machine == nil {
		machine = resolution.Discover()
	}
	return &resolvedSink{machine: machine}
}

func (s *resolvedSink) {{Write}}(r {{Record}}) error {
	return s.{{Write}}Context(context.Background(), r)
}

// Rebind forgets the bound service and resolves it again [LOG-S12]. A failure
// leaves the sink unbound.
func (s *resolvedSink) Rebind(ctx context.Context) error {
	_, err := s.bind(ctx, true)
	return err
}

// bind returns the bound client, or resolves {{contract}}, joining the
// resolution in progress. The resolution runs on its own goroutine without the
// caller's deadline, so a start of the installed runtime has the activation
// budget; the caller waits for it within ctx, and a caller that stops waiting
// leaves it running for the next binding.
func (s *resolvedSink) bind(ctx context.Context, again bool) (*wire.{{Client}}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if again && s.flight == nil {
		s.bound = nil
	}
	if s.bound != nil {
		bound := s.bound
		s.mu.Unlock()
		return bound, nil
	}
	flight := s.flight
	if flight == nil {
		flight = &bindFlight{done: make(chan struct{})}
		s.flight = flight
		go s.resolve(context.WithoutCancel(ctx), flight)
	}
	s.mu.Unlock()
	select {
	case <-flight.done:
		return flight.bound, flight.err
	case <-ctx.Done():
		return nil, fmt.Errorf("logging: binding still in progress: %w", ctx.Err())
	}
}

func (s *resolvedSink) resolve(ctx context.Context, flight *bindFlight) {
	binding, err := s.resolveContract(ctx, {{contract}})
	if err == nil {
		flight.bound = wire.New{{Client}}(binding.Transport())
	}
	flight.err = err
	s.mu.Lock()
	s.flight = nil
	if err == nil {
		s.bound = flight.bound
		s.everBound.Store(true)
	}
	s.mu.Unlock()
	close(flight.done)
}

// resolveContract binds one contract of the capability, local to this
// machine, through the sink's Machine.
func (s *resolvedSink) resolveContract(ctx context.Context, contract string) (resolution.Binding, error) {
	return s.machine.ResolveService(ctx, contract, resolution.Requirements{Scope: facadewire.ScopeLocal})
}

// {{Write}}Context binds within ctx and writes within ctx.
func (s *resolvedSink) {{Write}}Context(ctx context.Context, r {{Record}}) error {
	bound, err := s.bind(ctx, false)
	if err != nil {
		return err
	}
	return bound.WithContext(ctx).{{Write}}(r)
}

// adoptedSink is the sink under Default, NewDefaultHandler and Resolve. Every
// record goes into an AsyncSink from the first write, so a log statement never
// waits on resolution or on the runtime's start. The delivery goroutine binds,
// starts a stopped installed runtime, and retries with backoff while the
// service is absent; the queue keeps up to its capacity meanwhile [LOG-S11,
// LOG-S12].
type adoptedSink struct {
	resolved *resolvedSink
	// native receives the records while the machine offers no logging
	// service, when the adopter installed one [LOG-S15].
	native slog.Handler
	opts   AsyncOptions
	mu     sync.Mutex
	queue  *AsyncSink
	// closed is set by close; a later write gets ErrSinkClosed and starts
	// no delivery goroutine.
	closed bool
}

// newAdoptedHandler is the handler of Default, NewDefaultHandler and Resolve,
// bound through opts.Machine.
func newAdoptedHandler(opts *Options) *Handler {
	o := Options{}
	if opts != nil {
		o = *opts
	}
	sink := &adoptedSink{resolved: newResolvedSink(o.Machine), native: o.Native, opts: AsyncOptions{
		Program: o.Program, OnOverflow: o.OnOverflow, OnFailure: o.OnFailure, OnRecovery: o.OnRecovery,
	}}
	return NewHandler(sink, &o)
}

func (s *adoptedSink) {{Write}}(r {{Record}}) error {
	return s.{{Write}}Context(context.Background(), r)
}

// {{Write}}Context refuses a record whose caller already cancelled and
// otherwise queues it without waiting.
func (s *adoptedSink) {{Write}}Context(ctx context.Context, r {{Record}}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	queue := s.start()
	if queue == nil {
		return ErrSinkClosed
	}
	return queue.{{Write}}(r)
}

// start returns the queue, starting it on the first write, and nil after close
// when no record was ever written.
func (s *adoptedSink) start() *AsyncSink {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queue == nil && !s.closed {
		var inner Sink = s.resolved
		if s.native != nil {
			inner = &nativeFallback{resolved: s.resolved, native: s.native}
		}
		// The write timeout bounds each write after the binding, which waits
		// as long as the runtime answers (afterBinding).
		opts := s.opts
		opts.WriteTimeout = -1
		s.queue = NewAsyncSink(afterBinding{resolved: s.resolved, inner: inner}, opts)
	}
	return s.queue
}

// afterBinding delivers through inner once the sink is bound. Binding takes no
// time of its own: a runtime proving a program it has not seen before may take
// seconds, and the record waits in the queue meanwhile. Only the write that
// follows is bounded, by DefaultWriteTimeout [LOG-S11, LOG-S12].
type afterBinding struct {
	resolved *resolvedSink
	inner    Sink
}

func (a afterBinding) {{Write}}(r {{Record}}) error {
	return a.{{Write}}Context(context.Background(), r)
}

func (a afterBinding) {{Write}}Context(ctx context.Context, r {{Record}}) error {
	//unchecked: a failed binding is the error inner's write reports, or inner's native fallback takes the record
	_, _ = a.resolved.bind(ctx, false)
	write, cancel := context.WithTimeout(ctx, DefaultWriteTimeout)
	defer cancel()
	if sink, ok := a.inner.(interface {
		{{Write}}Context(context.Context, {{Record}}) error
	}); ok {
		return sink.{{Write}}Context(write, r)
	}
	return a.inner.{{Write}}(r)
}

// Rebind resolves the service again through inner.
func (a afterBinding) Rebind(ctx context.Context) error {
	if rebinder, ok := a.inner.(Rebinder); ok {
		return rebinder.Rebind(ctx)
	}
	return nil
}

// check binds within ctx and keeps the binding for later records.
func (s *adoptedSink) check(ctx context.Context) error {
	_, err := s.resolved.bind(ctx, false)
	return err
}

// close drains the queue until ctx is done, or for DefaultCloseTimeout when ctx
// has no deadline. A sink that never bound tries once more within ctx; without
// a deadline that binding waits as long as the runtime answers, since a runtime
// proving a program it has not seen before may take seconds. When it fails the
// sink stops at once, counts every queued record Failed, and returns the
// resolution error [LOG-S11]. With a native handler and a machine that offers
// no logging service, the queue drains to native [LOG-S15].
func (s *adoptedSink) close(ctx context.Context) (AsyncCounts, error) {
	s.mu.Lock()
	s.closed = true
	queue := s.queue
	s.mu.Unlock()
	if queue == nil {
		return AsyncCounts{}, nil
	}
	if !s.resolved.everBound.Load() {
		if err := s.check(ctx); err != nil && (s.native == nil || !notOffered(err)) {
			stopped, stop := context.WithCancel(ctx)
			stop()
			//unchecked: the queue closes on a cancelled context only to count what it held; the resolution error is the one returned
			_, _ = queue.Close(stopped)
			// The queue's deliveries honour cancellation (afterBinding), so it
			// ends at once and its counts are final.
			<-queue.done
			counts := queue.Counts()
			counts.Failed, counts.Abandoned = counts.Failed+counts.Abandoned, 0
			counts.LastError = err.Error()
			return counts, fmt.Errorf("logging: %d records not delivered: %w", counts.Failed, err)
		}
	}
	if _, ok := ctx.Deadline(); !ok {
		bounded, cancel := context.WithTimeout(ctx, DefaultCloseTimeout)
		defer cancel()
		ctx = bounded
	}
	counts, err := queue.Close(ctx)
	if err != nil {
		<-queue.done
		counts = queue.Counts()
	}
	return counts, err
}

func (s *adoptedSink) async() *AsyncSink {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queue
}
`

const goQueuedNativeTemplate = `package logging

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	facade "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "{{wire}}"
)

// nativeRecheckInterval is how long records go to the native handler before
// the machine is asked again whether it offers the logging service: the
// definition's {{native_recheck_interval_ms}} [LOG-S15].
var nativeRecheckInterval = time.Duration(wire.{{native_recheck_interval_ms}}) * time.Millisecond

// errDeliveredNative is a delivery the native handler took. AsyncSink counts
// it Native.
var errDeliveredNative = errors.New("logging: record delivered to the native handler")

// DefaultWithNative is Default with the native handler an adopter installs
// beside the facade [LOG-S15]. While this machine answers that it offers no
// logging service (no OA runtime is installed, or the runtime has no logging
// registration), records go to native, typically
// slog.NewTextHandler(os.Stderr, nil), and are counted Native. The machine is
// asked again after the definition's {{native_recheck_interval_ms}}, and a
// runtime installed later takes over without a restart. Every other failure
// stays the resolution error of LOG-S11, and records wait in the queue for the
// service. A nil native is Default.
func DefaultWithNative(program string, native slog.Handler) *Handler {
	return NewDefaultHandler(&Options{Program: program, Native: native})
}

// notOffered reports a definite answer that this machine offers no logging
// service: no trusted runtime installation, a platform no runtime supports, or
// the resolver's unavailable [LOG-S15].
func notOffered(err error) bool {
	if errors.Is(err, bootstrap.ErrNoTrustedInstallation) {
		return true
	}
	var refused *resolution.Error
	if errors.As(err, &refused) {
		return refused.Status == resolution.ErrorStatus(facade.ResolutionStatusUnavailable.String()) || refused.Platform != ""
	}
	return false
}

// nativeFallback is the inner sink of an adopted handler given a native
// handler. It binds and writes as the resolved sink does, and sends records to
// native while the machine offers no logging service.
type nativeFallback struct {
	resolved *resolvedSink
	native   slog.Handler
	mu       sync.Mutex
	active   bool      // records go to native
	recheck  time.Time // the next time the machine is asked again
}

func (f *nativeFallback) {{Write}}(r {{Record}}) error {
	return f.{{Write}}Context(context.Background(), r)
}

// {{Write}}Context delivers to the service, or to native while the fallback is
// active and its recheck is not due. It returns errDeliveredNative for a record
// native took.
func (f *nativeFallback) {{Write}}Context(ctx context.Context, r {{Record}}) error {
	f.mu.Lock()
	active, due := f.active, !time.Now().Before(f.recheck)
	f.mu.Unlock()
	if active && !due {
		return f.toNative(ctx, r)
	}
	bound, err := f.resolved.bind(ctx, false)
	if f.fallsBack(err) {
		f.enter(ctx, err)
		return f.toNative(ctx, r)
	}
	if err != nil {
		return err
	}
	f.leave(ctx)
	return bound.WithContext(ctx).{{Write}}(r)
}

// Rebind resolves again. Before the first binding, an answer that the machine
// offers no logging service activates the fallback, and the retry's record
// goes to native.
func (f *nativeFallback) Rebind(ctx context.Context) error {
	err := f.resolved.Rebind(ctx)
	if f.fallsBack(err) {
		f.enter(ctx, err)
		return nil
	}
	return err
}

// fallsBack reports a not-offered answer before the first binding. A failure
// after a successful binding is that binding's, and its records wait for the
// service [LOG-S12, LOG-S15].
func (f *nativeFallback) fallsBack(err error) bool {
	return notOffered(err) && !f.resolved.everBound.Load()
}

func (f *nativeFallback) enter(ctx context.Context, cause error) {
	f.mu.Lock()
	was := f.active
	f.active, f.recheck = true, time.Now().Add(nativeRecheckInterval)
	f.mu.Unlock()
	if !was {
		f.line(ctx, slog.LevelWarn, {{contract}}+" not offered: "+failureClass(cause))
	}
}

func (f *nativeFallback) leave(ctx context.Context) {
	f.mu.Lock()
	was := f.active
	f.active = false
	f.mu.Unlock()
	if was {
		f.line(ctx, slog.LevelInfo, {{contract}}+" offered again; records go to the service")
	}
}

func (f *nativeFallback) line(ctx context.Context, level slog.Level, msg string) {
	if f.native.Enabled(ctx, level) {
		//unchecked: the native handler is the adopter's; a failure there has nowhere else to go
		_ = f.native.Handle(ctx, slog.NewRecord(time.Now(), level, msg, 0))
	}
}

// slogLevelOf maps a definition level back onto slog's landmarks, the inverse
// of levelOf [LOG-R3, LOG-R4].
func slogLevelOf(l int64) slog.Level {
	switch {
	case l >= wire.{{level_error}}:
		return slog.LevelError + slog.Level(l-wire.{{level_error}})
	case l >= wire.{{level_warn}}:
		return slog.LevelWarn + slog.Level(l-wire.{{level_warn}})
	case l >= wire.{{level_info}}:
		return slog.LevelInfo + slog.Level(l-wire.{{level_info}})
	default:
		return slog.LevelDebug + slog.Level(l-wire.{{level_debug}})
	}
}

// toNative hands the record to native with its time, level, message and
// attributes. The identity chain stays behind: no receiving service stamps it.
// A record native does not enable, or fails to handle, is still counted Native.
func (f *nativeFallback) toNative(ctx context.Context, r {{Record}}) error {
	level := slogLevelOf(r.{{.level}})
	if f.native.Enabled(ctx, level) {
		at, err := time.Parse(time.RFC3339Nano, r.{{.time}})
		if err != nil {
			at = time.Now()
		}
		record := slog.NewRecord(at, level, r.{{.msg}}, 0)
		keys := make([]string, 0, len(r.{{.attrs}})+1)
		for k := range r.{{.attrs}} {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			record.AddAttrs(slog.String(k, r.{{.attrs}}[k]))
		}
		if r.{{.job}} != "" {
			record.AddAttrs(slog.String("job", r.{{.job}}))
		}
		//unchecked: the native handler is the adopter's; a failure there has nowhere else to go
		_ = f.native.Handle(ctx, record)
	}
	return errDeliveredNative
}
`
