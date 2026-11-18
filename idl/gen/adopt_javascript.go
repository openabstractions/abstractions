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
	imports := []string{pascalCase(sink.Name) + "Client", pascalCase(crash.Name) + "Client", "installCrashHook", camelCase("max_message_bytes")}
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
// start resolves the sink through the facade now and returns Started, a
// ResolvedSink with %[8]s. It attaches the sink to the console:
// console.%[13]s each still write their output and also queue one
// record at their level, with the message console prints. Started's close
// detaches the console first. start then installs installCrashHook over
// %[2]s, which reports an uncaught exception and ends the process as Node
// would. With no runtime, start rejects with the facade's ResolutionError and
// installs nothing [LOG-S11]. A runtime that offers no crash service keeps the
// sink: one warn record names the refusal and crashes are not reported.
import {format} from 'node:util';
import {Machine, ResolutionError, runtimeUnavailable} from %[4]q;
import {ResolvedSink} from %[5]q;
import {%[3]s} from %[6]q;

const sinkContract = %[1]q;
const crashContract = %[2]q;

// The console methods start attaches to, each with its records' level.
const consoleLevels = {%[12]s};
// Each Started's console detacher, which its close calls.
const detachers = new WeakMap();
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
%[7]s      /** Detaches the console, then closes the sink. */
      close(timeout) {
        detachers.get(this)?.();
        detachers.delete(this);
        return super.close(timeout);
      }
    };
  }
  return Started;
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
  const bound = machine ?? await installedMachine();
  const resolve = (contract) => bound.resolveService(contract, {scope: 'local'});
  const sink = async () => (await resolve(sinkContract)).client(%[10]sClient);
  const first = await sink();
  let reporter = null, refusal = null;
  try {
    reporter = (await resolve(crashContract)).client(%[11]sClient);
  } catch (error) {
    if (!(error instanceof ResolutionError)) throw error;
    refusal = error;
  }
  const log = new (startedClass())(first, {rebind: sink, program});
  detachers.set(log, attachConsole(log));
  if (reporter === null) log.warn(`+"`${crashContract} not offered (${refusal.status}); crashes are not reported`"+`);
  else installCrashHook(reporter, program);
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
%[5]s}

/**
 * Sends this program's records to %[1]s and reports its crash through
 * %[2]s. The console's debug, info, warn, error and log also queue a
 * record each until Started's close. With no runtime it rejects with
 * ResolutionError and installs nothing.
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
