package main

import (
	"fmt"
	"strconv"
	"strings"
)

// The JavaScript queued client is the facade package's ./logging entry,
// logging.js and logging.d.ts under abstraction-facade/javascript: ResolvedSink,
// its bounded queue and asynchronous delivery loop, WriteTimeoutError,
// failureClass, instant and gapMessage, and the re-export of the generated
// start (adopt_javascript.go). It imports the sink's generated client module
// under the definition's JavaScript namespace (for example
// --namespace=javascript=abstraction.logging.client), which carries the record
// constructors, the queue constants and the level constants, and the facade's
// ResolutionError from index.js.
const (
	jsQueuedPath  = "logging.js"
	jsQueuedTypes = "logging.d.ts"
)

func init() {
	queuedEmitters["javascript"] = queuedEmitter{files: []queuedFile{
		{path: jsQueuedPath, emit: jsQueued},
		{path: jsQueuedTypes, emit: jsQueuedDecl},
	}}
}

// jsQueuedImports are the queued constants logging.js reads from the sink's
// client module; the generate target's -only list names each of them.
var jsQueuedImports = []string{
	"default_async_capacity", "default_initial_backoff_ms", "default_max_backoff_ms",
	"default_write_timeout_ms", "writer_backoff_jitter_percent", "level_warn",
	"default_close_timeout_ms", "max_message_bytes", queuedGapMessage,
}

// jsIPCConstants is identity.thrift's constants module in the facade package,
// and jsIPCInvalidArgument and jsIPCTooLarge the statuses a connector's
// FrameError carries for a frame it refused before sending, over the caller's
// own maximum and over the endpoint's (abstraction-ipc IPC-E1).
const (
	jsIPCConstants       = "js/abstraction/ipc/constants/index.mjs"
	jsIPCInvalidArgument = "ipc_invalid_argument"
	jsIPCTooLarge        = "ipc_too_large"
	// jsNativeConnector is the native connector's package, which one-line
	// adoption imports for its connector and which exports FrameError.
	jsNativeConnector = "@openabstractions/ipc"
)

// jsPerHundred is the scale of a _percent constant. The literal check forbids
// the number itself, which default_initial_backoff_ms shares.
const jsPerHundred = 10 * 10

func jsQueued(def *Definition, q queuedClient) (string, error) {
	values, err := scriptQueuedValues(def, q, "javascript")
	if err != nil {
		return "", err
	}
	ns := namespaceFor(def.Namespaces, "javascript")
	if ns == "" {
		return "", fmt.Errorf("the JavaScript queued client needs a javascript namespace for the sink's client module")
	}
	clientDir := "js/" + strings.ReplaceAll(ns, ".", "/")
	imports := []string{"new" + pascalCase(values["Record"]), "new" + pascalCase(values["Attestation"]), "Refusal"}
	for _, name := range append(append([]string{}, queuedConstantNames...), queuedGapMessage) {
		values["c."+name] = camelCase(name)
		if contains(jsQueuedImports, name) {
			imports = append(imports, camelCase(name))
		}
	}
	values["newRecord"] = imports[0]
	values["newAttestation"] = imports[1]
	values["imports"] = strings.Join(imports, ", ")
	values["client"] = strconv.Quote("./" + clientDir + "/index.mjs")
	values["root"] = strconv.Quote("./index.js")
	values["adopt"] = strconv.Quote("./" + jsAdoptPath)
	values["perHundred"] = strconv.Itoa(jsPerHundred)
	values["contractString"] = strconv.Quote(q.Service.WireName)
	values["truncated"] = strconv.Quote(queuedTruncated)
	values["ipc"] = strconv.Quote("./" + jsIPCConstants)
	values["invalidArgument"] = camelCase(jsIPCInvalidArgument)
	values["tooLarge"] = camelCase(jsIPCTooLarge)
	values["connector"] = strconv.Quote(jsNativeConnector)
	return scriptFill(jsQueuedTemplate, values)
}

func jsQueuedDecl(def *Definition, q queuedClient) (string, error) {
	values, err := scriptQueuedValues(def, q, "javascript")
	if err != nil {
		return "", err
	}
	values["root"] = strconv.Quote("./index.js")
	values["adopt"] = strconv.Quote("./" + jsAdoptPath)
	return scriptFill(jsQueuedDeclTemplate, values)
}

const jsQueuedTemplate = `// A resolved logging sink with a bounded queue [LOG-S12, LOG-S13], and the
// generated one-line adoption [LOG-S17].
//
// write() queues a record and returns at once. One asynchronous delivery loop
// hands the queued records to the sink in order. The queue holds capacity
// records (defaultAsyncCapacity, {{v.default_async_capacity}}), counting the record
// being delivered, and a full queue drops the newest record and counts it. A
// failed delivery keeps its record at the head, rebinds at once, then retries
// after defaultInitialBackoffMs ({{v.default_initial_backoff_ms}} ms), doubling up to
// defaultMaxBackoffMs ({{v.default_max_backoff_ms}} ms) with writerBackoffJitterPercent
// ({{v.writer_backoff_jitter_percent}} percent) jitter, rebinding before each retry. Each
// delivery is bounded by writeTimeout (defaultWriteTimeoutMs,
// {{v.default_write_timeout_ms}} ms). A record that can never be delivered, because it
// does not encode (Refusal) or the native connector refused it before sending
// for exceeding a frame (its FrameError, status ipcInvalidArgument or
// ipcTooLarge, nothing transferred), is
// counted failed and leaves the queue, and the next record goes at once: no
// rebind, no transition, failing unchanged. write() cuts a message longer than
// maxMessageBytes ({{v.max_message_bytes}}) bytes of UTF-8 on a character boundary and
// marks the record logging.truncated [LOG-R8, LOG-K6]. A recovery first delivers one gap record at
// levelWarn naming the records dropped since the last delivery. The first time
// the queue is empty after a recovery, another gap record names the records
// dropped after the first was built. Records go to no other sink.
//
// The sink emits 'failure' (error, counts), 'recovery' (counts) and 'overflow'
// (counts) once per transition. With no listener for any of them, each
// transition is one line on process.stderr.
import {EventEmitter} from 'node:events';
import {ResolutionError} from {{root}};
import {{{imports}}} from {{client}};
import {{{invalidArgument}}, {{tooLarge}}} from {{ipc}};
export {start} from {{adopt}};

export const gapMessage = {{c.writer_gap_message}};
const backoffJitter = {{c.writer_backoff_jitter_percent}} / {{perHundred}};
const sinkContract = {{contractString}};

/** A delivery that did not settle within the write timeout. */
export class WriteTimeoutError extends Error {
  constructor(message) { super(message); this.name = 'WriteTimeoutError'; }
}

/** The default reporter's name for a failure: the resolution status, timeout or write_failed. */
export function failureClass(error) {
  if (error instanceof ResolutionError || (error?.name === 'ResolutionError' && typeof error.status === 'string')) return error.status;
  if (error instanceof WriteTimeoutError || error?.name === 'TimeoutError') return 'timeout';
  return 'write_failed';
}

/** A fixed-width UTC instant with microseconds [LOG-R7]. */
export function instant(date = new Date()) {
  return date.toISOString().replace(/\.(\d{3})Z$/, '.$1000Z');
}

// The native connector's FrameError, read once from {{connector}} when that
// package is present; null without it.
let connectorFrameError;
async function frameErrorClass() {
  if (connectorFrameError === undefined) {
    try {
      ({FrameError: connectorFrameError = null} = await import({{connector}}));
    } catch {
      connectorFrameError = null;
    }
  }
  return connectorFrameError;
}

// Whether no retry can deliver the record: it does not encode, or the native
// connector refused it before sending because it exceeds a frame. Another
// error, whatever its fields, is retried.
async function undeliverable(error) {
  if (error instanceof Refusal) return true;
  const FrameError = await frameErrorClass();
  return FrameError !== null && error instanceof FrameError &&
    (error.status === {{invalidArgument}} || error.status === {{tooLarge}}) && error.transferred === 0;
}

const utf8 = new TextEncoder();

// The record with its message cut to maxMessageBytes of UTF-8 on a character
// boundary and marked logging.truncated, or the record itself when it fits.
function cutMessage(record) {
  const text = record.{{r.msg}};
  if (typeof text !== 'string' || text.length * 3 <= {{c.max_message_bytes}}) return record;
  const data = utf8.encode(text);
  if (data.length <= {{c.max_message_bytes}}) return record;
  let end = {{c.max_message_bytes}};
  while (end > 0 && (data[end] & 0xc0) === 0x80) end--;
  return {...record, {{r.msg}}: new TextDecoder().decode(data.subarray(0, end)), {{r.attrs}}: {...record.{{r.attrs}}, [{{truncated}}]: 'true'}};
}

const sleep = (ms, signal) => new Promise((resolve) => {
  const timer = setTimeout(() => { signal.removeEventListener('abort', done); resolve(); }, ms);
  const done = () => { clearTimeout(timer); resolve(); };
  signal.addEventListener('abort', done, {once: true});
});

function positive(name, value) {
  if (!Number.isFinite(value) || value <= 0) throw new TypeError(name + ' must be a positive number');
}

export class ResolvedSink extends EventEmitter {
  #sink; #rebind; #options; #queue = []; #counts; #closed = false; #overflowing = false;
  // #lost: dropped records no delivered gap record reported; #reported: the
  // dropped count the latest gap record carries; #since: the current failure
  // began, or the previous gap record's until while draining; #until: the until
  // of the latest gap record built; #draining: a recovery happened and the queue
  // has not been empty since.
  #lost = 0; #reported = 0; #since = null; #until = null; #draining = false; #pending = null; #stop = new AbortController();
  #wake = null; #loop;

  /**
   * sink has write(record) returning a promise. rebind resolves the service
   * again and returns the new sink, or rejects with the resolution error.
   */
  constructor(sink, {rebind = null, capacity = {{c.default_async_capacity}}, writeTimeout = {{c.default_write_timeout_ms}}, initialBackoff = {{c.default_initial_backoff_ms}}, maxBackoff = {{c.default_max_backoff_ms}}, program = ''} = {}) {
    super();
    if (typeof sink?.write !== 'function') throw new TypeError('sink must provide write(record)');
    if (rebind !== null && typeof rebind !== 'function') throw new TypeError('rebind must be a function');
    if (!Number.isInteger(capacity) || capacity < 1) throw new TypeError('capacity must be a positive integer');
    if (writeTimeout !== null) positive('writeTimeout', writeTimeout);
    positive('initialBackoff', initialBackoff);
    positive('maxBackoff', maxBackoff);
    if (typeof program !== 'string') throw new TypeError('program must be a string');
    this.#sink = sink;
    this.#rebind = rebind;
    this.#options = {capacity, writeTimeout, initialBackoff, maxBackoff, program};
    this.#counts = {accepted: 0, dropped: 0, written: 0, failed: 0, abandoned: 0, failing: false, lastError: ''};
    this.#loop = this.#run();
  }

  /** Resolves {{contract}} now through machine and rebinds the same way. */
  static async resolve(machine, SinkClient, {guarantees = [], scope = 'local', ...options} = {}) {
    const resolve = async () => (await machine.resolveService(sinkContract, {guarantees, scope})).client(SinkClient);
    return new ResolvedSink(await resolve(), {...options, rebind: resolve});
  }

  /** A snapshot: accepted, dropped, written, failed, abandoned, queued, failing and lastError. */
  counts() { return Object.freeze({...this.#counts, queued: this.#queue.length}); }

  /**
   * Queues the record. Returns false when it was dropped or the sink is closed.
   * A message longer than maxMessageBytes is cut and the record marked logging.truncated.
   */
  write(record) {
    if (this.#closed) return false;
    if (this.#queue.length < this.#options.capacity) {
      this.#queue.push(cutMessage(record));
      this.#counts.accepted += 1;
      this.#notify();
      return true;
    }
    this.#counts.dropped += 1;
    this.#lost += 1;
    if (!this.#overflowing) {
      this.#overflowing = true;
      this.#transition('overflow', null, this.counts());
    }
    return false;
  }

  /** Builds a record with the writer's hop 0 claim and queues it. */
  log(level, message, attrs = {}) {
    return this.write(this.#record(level, message, attrs));
  }

  /**
   * Stops accepting records and delivers the queue until timeout milliseconds
   * pass, by default defaultCloseTimeoutMs. At the timeout the record being
   * delivered is counted failed and the records behind it abandoned. Resolves
   * to the counts.
   */
  async close(timeout = {{c.default_close_timeout_ms}}) {
    this.#closed = true;
    this.#notify();
    let timer;
    const expired = new Promise((resolve) => { timer = setTimeout(() => resolve(true), timeout); });
    const timedOut = await Promise.race([this.#loop.then(() => false), expired]);
    clearTimeout(timer);
    if (timedOut) {
      this.#stop.abort();
      this.#notify();
      await this.#loop;
    }
    return this.counts();
  }

  #record(level, message, attrs) {
    const claim = {{newAttestation}}();
    claim.{{a.by}} = 'self';
    claim.{{a.verified}} = false;
    claim.{{a.hop}} = 0n;
    claim.{{a.program}} = this.#options.program;
    claim.{{a.uid}} = -1n;
    claim.{{a.gid}} = -1n;
    claim.{{a.pid}} = -1n;
    const record = {{newRecord}}();
    record.{{r.schema}} = 1n;
    record.{{r.time}} = instant();
    record.{{r.level}} = BigInt(level);
    record.{{r.msg}} = message;
    record.{{r.attrs}} = {...attrs};
    record.{{r.identity}} = [claim];
    return record;
  }

  #notify() {
    const wake = this.#wake;
    this.#wake = null;
    if (wake) wake();
  }

  #transition(name, error, counts) {
    const listening = this.listenerCount('failure') + this.listenerCount('recovery') + this.listenerCount('overflow') > 0;
    if (listening) {
      if (name === 'failure') this.emit('failure', error, counts); else this.emit(name, counts);
      return;
    }
    const line = name === 'failure'
      ? 'abstraction.logging: service unreachable (' + failureClass(error) + '); ' + counts.queued + ' queued, ' + counts.dropped + ' dropped'
      : name === 'overflow'
        ? 'abstraction.logging: queue full, dropping newest records; ' + counts.queued + ' queued, ' + counts.dropped + ' dropped'
        : 'abstraction.logging: delivering again; ' + counts.dropped + ' dropped';
    process.stderr.write(line + '\n');
  }

  async #run() {
    for (;;) {
      if (this.#stop.signal.aborted) {
        this.#counts.abandoned += this.#queue.length;
        this.#queue.length = 0;
        return;
      }
      try {
        await this.#reportDrained();
      } catch (error) {
        if (this.#stop.signal.aborted || !(await this.#retry(error))) {
          this.#counts.abandoned += this.#queue.length;
          this.#queue.length = 0;
          return;
        }
        continue;
      }
      if (this.#queue.length === 0) {
        if (this.#closed) return;
        const {signal} = this.#stop;
        await new Promise((resolve) => {
          const done = () => { signal.removeEventListener('abort', done); resolve(); };
          this.#wake = done;
          signal.addEventListener('abort', done, {once: true});
        });
        continue;
      }
      try {
        await this.#deliver(this.#queue[0]);
      } catch (error) {
        if (!this.#stop.signal.aborted && await undeliverable(error)) {
          // No retry delivers this record: counted failed, it leaves the queue
          // and the next record goes at once [LOG-S12].
          this.#pop();
          this.#counts.failed += 1;
          this.#counts.lastError = String(error?.message ?? error);
          continue;
        }
        if (this.#stop.signal.aborted || !(await this.#retry(error))) {
          if (this.#queue.length > 0) { this.#pop(); this.#counts.failed += 1; }
          this.#counts.abandoned += this.#queue.length;
          this.#queue.length = 0;
          return;
        }
        continue;
      }
      this.#pop();
      this.#counts.written += 1;
      if (!this.#draining) this.#lost = 0;
    }
  }

  // The first time the queue is empty after a recovery, delivers a gap record for
  // the records dropped after the recovery's gap record was built [LOG-S13].
  async #reportDrained() {
    if (!this.#draining || this.#queue.length > 0) return;
    if (this.#lost === 0) {
      this.#draining = false;
      return;
    }
    await this.#deliver(this.#gapRecord());
    this.#lost -= this.#reported;
    this.#since = this.#until;
  }

  #pop() {
    this.#queue.shift();
    if (this.#queue.length === 0) this.#overflowing = false;
  }

  // One delivery, bounded by the write timeout and by close. A delivery that
  // timed out is awaited, within the next one's timeout, before the sink is
  // called again.
  async #deliver(record) {
    const {writeTimeout} = this.#options;
    const bounded = (promise, message) => {
      if (writeTimeout === null) return this.#stoppable(promise);
      let timer;
      const timeout = new Promise((_, reject) => { timer = setTimeout(() => reject(new WriteTimeoutError(message)), writeTimeout); });
      return this.#stoppable(Promise.race([promise, timeout])).finally(() => clearTimeout(timer));
    };
    if (this.#pending) {
      await bounded(this.#pending, 'abstraction.logging: delivery exceeded its write timeout: an earlier delivery has not returned');
      this.#pending = null;
    }
    const attempt = Promise.resolve().then(() => this.#sink.write(record));
    const settled = attempt.then(() => undefined, () => undefined);
    try {
      await bounded(attempt, 'abstraction.logging: delivery exceeded its write timeout (' + writeTimeout + ' ms)');
    } catch (error) {
      if (error instanceof WriteTimeoutError || this.#stop.signal.aborted) this.#pending = settled;
      throw error;
    }
  }

  #stoppable(promise) {
    const {signal} = this.#stop;
    if (signal.aborted) return Promise.reject(new Error('abstraction.logging: sink closed'));
    return new Promise((resolve, reject) => {
      const stopped = () => reject(new Error('abstraction.logging: sink closed'));
      signal.addEventListener('abort', stopped, {once: true});
      promise.then(resolve, reject).finally(() => signal.removeEventListener('abort', stopped));
    });
  }

  async #rebindOnce() {
    if (this.#rebind === null) return;
    const sink = await this.#stoppable(Promise.resolve().then(() => this.#rebind()));
    if (typeof sink?.write !== 'function') throw new TypeError('rebind must return a sink with write(record)');
    this.#sink = sink;
  }

  async #retry(cause) {
    this.#counts.failing = true;
    this.#counts.lastError = String(cause?.message ?? cause);
    if (!this.#draining) this.#since = new Date();
    try { await this.#rebindOnce(); } catch (error) { cause = error; }
    this.#counts.lastError = String(cause?.message ?? cause);
    this.#transition('failure', cause, this.counts());
    let delay = this.#options.initialBackoff;
    for (;;) {
      await sleep(delay * (1 - backoffJitter + 2 * backoffJitter * Math.random()), this.#stop.signal);
      if (this.#stop.signal.aborted) return false;
      delay = Math.min(delay * 2, this.#options.maxBackoff);
      try {
        await this.#rebindOnce();
        await this.#deliver(this.#gapRecord());
      } catch (error) {
        if (this.#stop.signal.aborted) return false;
        this.#counts.lastError = String(error?.message ?? error);
        continue;
      }
      if (this.#stop.signal.aborted) return false;
      this.#counts.failing = false;
      this.#lost -= this.#reported;
      this.#since = this.#until;
      this.#draining = true;
      this.#transition('recovery', null, this.counts());
      return true;
    }
  }

  #gapRecord() {
    this.#reported = this.#lost;
    const until = new Date();
    this.#until = until;
    const record = this.#record({{c.level_warn}}, gapMessage, {dropped: String(this.#lost), since: instant(this.#since ?? until), until: instant(until)});
    record.{{r.time}} = instant(until);
    return record;
  }
}
`

const jsQueuedDeclTemplate = `// Declarations for logging.js, the facade's ./logging entry.
import {EventEmitter} from 'node:events';
import type {Machine} from {{root}};

/** The message of the gap record a recovery delivers. */
export declare const gapMessage: string;

/** A delivery that did not settle within the write timeout. */
export declare class WriteTimeoutError extends Error {
  constructor(message: string);
}

/** The default reporter's name for a failure: the resolution status, timeout or write_failed. */
export declare function failureClass(error: unknown): string;

/** A fixed-width UTC instant with microseconds. */
export declare function instant(date?: Date): string;

export interface SinkCounts {
  readonly accepted: number;
  readonly dropped: number;
  readonly written: number;
  readonly failed: number;
  readonly abandoned: number;
  readonly queued: number;
  readonly failing: boolean;
  readonly lastError: string;
}

export interface LogSink {
  write(record: unknown): Promise<void> | void;
}

export interface ResolvedSinkOptions {
  /** Resolves the service again and returns the new sink. */
  rebind?: (() => Promise<LogSink> | LogSink) | null;
  capacity?: number;
  /** Milliseconds; null leaves deliveries unbounded. */
  writeTimeout?: number | null;
  initialBackoff?: number;
  maxBackoff?: number;
  program?: string;
}

/**
 * A resolved {{contract}} sink with a bounded queue that retries and
 * rebinds when its service disappears. Emits 'failure' (error, counts),
 * 'recovery' (counts) and 'overflow' (counts); with no listener, each
 * transition is one line on process.stderr.
 */
export declare class ResolvedSink extends EventEmitter {
  constructor(sink: LogSink, options?: ResolvedSinkOptions);
  static resolve(machine: Machine, SinkClient: new (binding: unknown) => LogSink,
    options?: ResolvedSinkOptions & {guarantees?: string[]; scope?: 'any' | 'local' | 'remote'}): Promise<ResolvedSink>;
  counts(): SinkCounts;
  write(record: unknown): boolean;
  log(level: number, message: string, attrs?: Record<string, string>): boolean;
  close(timeout?: number): Promise<SinkCounts>;
  on(event: 'failure', listener: (error: unknown, counts: SinkCounts) => void): this;
  on(event: 'recovery' | 'overflow', listener: (counts: SinkCounts) => void): this;
}

export {start, type Started} from {{adopt}};
`
