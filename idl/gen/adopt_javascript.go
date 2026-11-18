package main

import (
	"fmt"
	"path"
	"strings"
)

// The JavaScript one-line adoption is a module of the facade package
// (abstraction-facade/javascript), which holds Machine, ResolutionError and
// ResolvedSink, and its declarations beside it. The same run emits the
// adopted sink's and the crash service's generated clients, with the level
// and crash constants (adoptConstants), into the facade under the
// definition's JavaScript namespace (for example
// -only=Sink,CrashReporter,...,level_debug,... and
// --namespace=javascript=abstraction.logging.client), and the adoption
// imports them from there. logging.js re-exports start, and logging.d.ts
// re-exports the declarations, so applications import both from
// @openabstractions/facade/logging.
const (
	jsAdoptPath  = "js/abstraction/logging/adopt.mjs"
	jsAdoptTypes = "js/abstraction/logging/adopt.d.mts"
)

func init() {
	adoptEmitters["javascript"] = adoptEmitter{path: jsAdoptPath, emit: jsAdopt,
		extra: []adoptFile{{jsAdoptTypes, jsAdoptDecl}}}
}

// adoptLevelMethods are the handle's methods, one per level constant
// (level_<method>), in adoptConstantNames order.
func adoptLevelMethods() []string {
	var out []string
	for _, name := range adoptConstantNames {
		if method, ok := strings.CutPrefix(name, "level_"); ok {
			out = append(out, method)
		}
	}
	return out
}

func jsAdopt(def *Definition) (string, error) {
	sink, crash, _, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	capability, _, _ := strings.Cut(sink.WireName, "/")
	clientDir := "js"
	if ns := namespaceFor(def.Namespaces, "javascript"); ns != "" {
		clientDir = "js/" + strings.ReplaceAll(ns, ".", "/")
	}
	client := relativeModule(path.Dir(jsAdoptPath), clientDir+"/index.mjs")
	root := relativeModule(path.Dir(jsAdoptPath), "index.js")
	logging := relativeModule(path.Dir(jsAdoptPath), "logging.js")
	var levels, consoleLevels strings.Builder
	// The console bridge cuts a message at the definition's max_message_bytes,
	// which the sink's client module carries (ruling 2026-11-24
	// generated-only 4(c)).
	imports := []string{pascalCase(sink.Name) + "Client", pascalCase(crash.Name) + "Client", "installCrashHook", camelCase("max_message_bytes"), camelCase("default_close_timeout_ms"), camelCase("default_write_timeout_ms")}
	for _, method := range adoptLevelMethods() {
		constant := camelCase("level_" + method)
		imports = append(imports, constant)
		fmt.Fprintf(&levels, "      /** Queues one record at %[2]s. */\n      %[1]s(message, attrs = {}) { return this.log(%[2]s, message, attrs); }\n", method, constant)
		fmt.Fprintf(&consoleLevels, "%s: %s, ", method, constant)
	}
	// console.log writes at the level console.info does.
	fmt.Fprintf(&consoleLevels, "log: %s", camelCase("level_info"))
	return fmt.Sprintf(`// One-line adoption of %[1]s with a crash hook on %[2]s
// [LOG-S11, LOG-S17, LOG-S18].
//
//   import {start} from '@openabstractions/facade/logging';
//   const log = await start('my-app');
//   log.info('worker started', {component: 'indexer'});
//
// start resolves at once to Started, a ResolvedSink with %[8]s. It
// attaches the sink to the console: console.%[13]s each still write
// their output and also queue one record at their level, with the message
// console prints. Started's close detaches the console first. start installs
// installCrashHook, which reports an uncaught exception over %[2]s and
// ends the process as Node would. Records queue from the first one; the
// delivery loop resolves the sink through the facade, waiting as long as the
// runtime answers, and retries with backoff while the service is absent
// [LOG-S11, LOG-S12].
//
// start never waits and never rejects for an absent runtime. Started's
// check(timeout) waits for the binding for up to timeout milliseconds (none:
// as long as the runtime answers) and rejects with the facade's
// ResolutionError when the sink cannot be resolved. close without a timeout
// waits for the first binding while the runtime answers; the records that
// were not delivered are counted failed and reported on process.stderr. The
// crash service resolves after the sink binds, or when a crash is reported. A
// runtime that offers no crash service keeps the sink: one warn record names
// the refusal and crashes are not reported.
import {format} from 'node:util';
import {Machine, ResolutionError, runtimeUnavailable} from %[4]q;
import {ResolvedSink, WriteTimeoutError} from %[5]q;
import {%[3]s} from %[6]q;

const sinkContract = %[1]q;
const crashContract = %[2]q;

// The console methods start attaches to, each with its records' level.
const consoleLevels = {%[12]s};
// Each Started's console detacher, which its close calls.
const detachers = new WeakMap();
// Each Started's binding: bind() resolves the sink or joins the resolution in
// progress, and everBound() tells whether one ever succeeded.
const bindings = new WeakMap();
// A console message is cut to maxMessageBytes of utf-8 on a character boundary
// and marked logging.truncated, as every writer cuts its own (LOG-K6). One large
// print then fits the binding's frame and never holds the queue's head.
const utf8 = new TextEncoder();

// The message console prints, bounded, and the attributes that mark a cut.
function bounded(text) {
  if (text.length * 3 <= maxMessageBytes) return [text, {}];
  const data = utf8.encode(text);
  if (data.length <= maxMessageBytes) return [text, {}];
  let end = maxMessageBytes;
  while (end > 0 && (data[end] & 0xc0) === 0x80) end--;
  return [new TextDecoder().decode(data.subarray(0, end)), {'logging.truncated': 'true'}];
}

// logging.js re-exports start, so ResolvedSink is read when start runs.
let Started = null;
function startedClass() {
  if (Started === null) {
    Started = class Started extends ResolvedSink {
%[7]s      /**
       * Waits until the sink is bound, for up to timeout milliseconds (none:
       * as long as the runtime answers). Rejects with the resolution error.
       */
      async check(timeout) {
        await within(bindings.get(this).bind(), timeout);
      }

      /**
       * Detaches the console, then closes the sink. Without a timeout, a sink
       * that never bound waits for its first binding as long as the runtime
       * answers, then the queue drains for defaultCloseTimeoutMs. When the
       * binding fails, every queued record is counted failed and one line on
       * process.stderr reports how many records were not delivered and why.
       */
      async close(timeout) {
        detachers.get(this)?.();
        detachers.delete(this);
        const began = Date.now();
        const binding = bindings.get(this);
        if (binding && !binding.everBound() && this.counts().accepted > 0) {
          try {
            await within(binding.bind(), timeout);
          } catch (error) {
            const counts = await super.close(0);
            const failed = counts.failed + counts.abandoned;
            process.stderr.write('abstraction.logging: ' + failed + ' records not delivered: ' + String(error?.message ?? error) + '\n');
            return Object.freeze({...counts, failed, abandoned: 0, lastError: String(error?.message ?? error)});
          }
        }
        return super.close(timeout === undefined ? defaultCloseTimeoutMs : Math.max(0, timeout - (Date.now() - began)));
      }
    };
  }
  return Started;
}

// within settles as promise does, or rejects once timeout milliseconds pass;
// with no timeout it waits for the promise.
function within(promise, timeout) {
  if (timeout === undefined || timeout === null) return promise;
  let timer;
  const expired = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error('abstraction.logging: binding still in progress')), timeout);
  });
  return Promise.race([promise, expired]).finally(() => clearTimeout(timer));
}

// Wraps each console method so it also queues a record on log, and returns
// the function that undoes it. A method another wrapper replaced since stays
// in place and passes through.
function attachConsole(log) {
  let attached = true, busy = false;
  const restore = [];
  for (const [method, level] of Object.entries(consoleLevels)) {
    const original = console[method];
    if (typeof original !== 'function') continue;
    const bridged = function (...args) {
      if (attached && !busy) {
        busy = true;
        try { log.log(level, ...bounded(format(...args))); } catch { /* the console keeps working */ } finally { busy = false; }
      }
      return original.apply(this, args);
    };
    console[method] = bridged;
    restore.push(() => { if (console[method] === bridged) console[method] = original; });
  }
  return () => {
    attached = false;
    for (const undo of restore) undo();
  };
}

// The installed runtime through @openabstractions/ipc's NativeConnector, which
// selects and verifies it at each resolution.
async function installedMachine() {
  try {
    const {NativeConnector} = await import('@openabstractions/ipc');
    return new Machine(null, {connector: new NativeConnector()});
  } catch (cause) {
    throw new ResolutionError(runtimeUnavailable, {capability: %[9]q, contract: sinkContract, lookedFor: 'the installed runtime', cause});
  }
}

/**
 * Sends this program's records to %[1]s and reports its crash. program is
 * the name the process gives itself, a claim. machine is a facade Machine; the
 * default selects the installed runtime through @openabstractions/ipc.
 */
export async function start(program, {machine = null} = {}) {
  if (typeof program !== 'string') throw new TypeError('program must be a string');
  let found = null;
  const machineOf = () => machine !== null ? Promise.resolve(machine)
    : (found ??= installedMachine().catch((error) => { found = null; throw error; }));
  const resolve = async (contract) => (await machineOf()).resolveService(contract, {scope: 'local'});
  let client = null, flight = null, bound = false, reporter = null, refused = false, log = null;
  const crashReporter = async () => {
    if (reporter === null && !refused) {
      try {
        reporter = (await resolve(crashContract)).client(%[11]sClient);
      } catch (error) {
        if (!(error instanceof ResolutionError)) return null;
        refused = true;
        log.warn(`+"`${crashContract} not offered (${error.status}); crashes are not reported`"+`);
      }
    }
    return reporter;
  };
  const bind = () => {
    if (client !== null) return Promise.resolve(client);
    flight ??= resolve(sinkContract).then((binding) => {
      client = binding.client(%[10]sClient);
      flight = null;
      if (!bound) {
        bound = true;
        crashReporter().catch(() => {});
      }
      return client;
    }, (error) => { flight = null; throw error; });
    return flight;
  };
  // The binding takes no time of its own; only the write after it is bounded
  // by the write timeout, so a slow first binding delivers the record once.
  const lazy = {write: async (record) => {
    const bound = await bind();
    let timer;
    const expired = new Promise((_, reject) => {
      timer = setTimeout(() => reject(new WriteTimeoutError('abstraction.logging: delivery exceeded its write timeout (' + defaultWriteTimeoutMs + ' ms)')), defaultWriteTimeoutMs);
    });
    try { return await Promise.race([Promise.resolve().then(() => bound.write(record)), expired]); } finally { clearTimeout(timer); }
  }};
  const rebind = () => {
    if (flight === null) client = null;
    return lazy;
  };
  log = new (startedClass())(lazy, {rebind, program, writeTimeout: null});
  bindings.set(log, {bind, everBound: () => bound});
  detachers.set(log, attachConsole(log));
  installCrashHook({report: async (crash) => (await crashReporter())?.report(crash)}, program);
  return log;
}
`, sink.WireName, crash.WireName, strings.Join(imports, ", "), root, logging, client, levels.String(),
		strings.Join(adoptLevelMethods(), ", "), capability, pascalCase(sink.Name), pascalCase(crash.Name),
		consoleLevels.String(), strings.Join(append(adoptLevelMethods(), "log"), ", ")), nil
}

// jsAdoptDecl is adopt.d.mts, the declarations of adopt.mjs.
func jsAdoptDecl(def *Definition) (string, error) {
	sink, crash, _, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	var methods strings.Builder
	for _, method := range adoptLevelMethods() {
		fmt.Fprintf(&methods, "  /** Queues one record at %s. */\n  %s(message: string, attrs?: Record<string, string>): boolean;\n", camelCase("level_"+method), method)
	}
	return fmt.Sprintf(`// Declarations for adopt.mjs.
import type {Machine} from %[3]q;
import type {ResolvedSink} from %[4]q;

/** The handle start returns: a ResolvedSink with one method per level. */
export interface Started extends ResolvedSink {
%[5]s  /**
   * Waits until the sink is bound, for up to timeout milliseconds (none: as
   * long as the runtime answers). Rejects with ResolutionError.
   */
  check(timeout?: number): Promise<void>;
}

/**
 * Sends this program's records to %[1]s and reports its crash through
 * %[2]s. The console's debug, info, warn, error and log also queue a
 * record each until Started's close. It resolves at once and never rejects
 * for an absent runtime; Started's check reports the resolution error.
 */
export declare function start(program: string, options?: {machine?: Machine | null}): Promise<Started>;
`, sink.WireName, crash.WireName, relativeModule(path.Dir(jsAdoptTypes), "index.js"), relativeModule(path.Dir(jsAdoptTypes), "logging.js"), methods.String()), nil
}

// relativeModule is the import specifier of target, a path under the output
// root, from a module in dir.
func relativeModule(dir, target string) string {
	up := strings.Repeat("../", len(strings.Split(dir, "/")))
	rel := strings.TrimPrefix(target, dir+"/")
	if rel != target {
		return "./" + rel
	}
	return up + target
}
