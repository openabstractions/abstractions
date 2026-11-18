// This retained document schedules UI callbacks. The signed native host owns
// the shared AppModel/MCP core and validates activation before issuing a ticket.
import * as native from './sdk/abstraction-facade/javascript/js/abstraction/facade/applications/index.mjs';

const key = new URL(location.href).searchParams.get('k');
const headers = {'X-Panel-Key': key};
const frame = document.getElementById('panel-content');
const controller = new AbortController();
let active = true;
// Custom native schemes have the standard URL origin "null". Resolve against
// this retained document and compare its explicit scheme/host at completion.
const url = (path) => new URL(path, location.href);
const request = async (path, options = {}) => fetch(url(path), {...options,
  headers: {...headers, ...options.headers}, cache: 'no-store'});
const retire = () => { active = false; controller.abort(); };

// MediationEnded is the host's end of mediation (410 Gone on read): the
// ordinary end of this document's work.
class MediationEnded extends Error {}

// ended reports whether error is the ordinary end of mediation: the host's
// 410, or the abort this document's own retire caused.
const ended = (error) => error instanceof MediationEnded || (!active && error?.name === 'AbortError');

// failed retires mediation. Any failure other than its ordinary end is logged
// with its type and stack first.
function failed(error) {
  if (!ended(error)) console.error('OpenAbstractions native host: mediation failed:', error);
  retire();
}

async function callbackFault(id) {
  const answer = await request('/native-host/write?call=' + encodeURIComponent(id) + '&fault=1',
    {method: 'POST', headers: {'Content-Type': 'application/octet-stream'}, body: new Uint8Array()});
  if (answer.status !== 204) throw new Error('Native callback fault was refused');
}

async function* incoming() {
  while (active) {
    const response = await request('/native-host/read', {signal: controller.signal});
    if (response.status === 204) continue;
    if (response.status === 410) throw new MediationEnded('Native mediation ended');
    if (!response.ok) throw new Error('Native read answered ' + response.status);
    const bytes = new Uint8Array(await response.arrayBuffer());
    if (bytes.length > 1048576) throw new Error('Native frame exceeds limit');
    const event = JSON.parse(new TextDecoder().decode(bytes));
    if (!event || typeof event.id !== 'string' || typeof event.request !== 'string' || !/^[0-9a-f]{1,16}$/.test(event.id) ||
        Object.keys(event).sort().join(',') !== 'id,request') throw new Error('Invalid native callback');
    let activation;
    try { activation = native.fromJson('ActivateRequest', new TextEncoder().encode(event.request)); }
    catch { await callbackFault(event.id); continue; }
    yield {id: event.id, activation};
  }
}

function credentialsDocument(target) {
  const doc = frame.contentDocument;
  const current = frame.contentWindow?.location;
  return doc && current?.protocol === target.protocol && current.host === target.host &&
    current.pathname === target.pathname ? doc : null;
}

// The page owns its data-ready mark. Load covers a new document and an
// immediate read covers a mark that was already set when we began waiting.
function awaitCredentialsDocument(target) {
  return new Promise((resolve, reject) => {
    // Issued callbacks outlive mediation retirement. This bound belongs to
    // the retained UI, whose own pagehide also ends the wait.
    const waitMs = 10000;
    const deadline = performance.now() + waitMs;
    let root;
    const finish = (doc, error) => {
      observer.disconnect();
      clearTimeout(timer);
      frame.removeEventListener('load', check);
      window.removeEventListener('pagehide', cancel);
      if (error) reject(error);
      else resolve(doc);
    };
    const cancel = () => finish(null);
    const check = () => {
      if (performance.now() >= deadline) { cancel(); return; }
      try {
        const doc = credentialsDocument(target);
        const nextRoot = doc?.documentElement;
        if (nextRoot !== root) {
          observer.disconnect();
          root = nextRoot;
          if (root) observer.observe(root, {attributes: true, attributeFilter: ['data-ready']});
        }
        if (root?.dataset.ready === '1') finish(doc);
      } catch (error) { finish(null, error); }
    };
    const observer = new MutationObserver(check);
    const timer = setTimeout(cancel, waitMs);
    frame.addEventListener('load', check);
    window.addEventListener('pagehide', cancel);
    check();
  });
}

// The shared activation hook has already validated the original payload against
// the signed verb schema. The window and page supply their own readiness proof.
async function openCredentials() {
  const target = url('/credentials-page');
  target.searchParams.set('k', key);
  if (!frame.contentWindow || frame.contentWindow.location.pathname !== target.pathname) frame.src = target.href;
  const doc = await awaitCredentialsDocument(target);
  if (!doc) return {outcome: 'unavailable', reason: 'Credentials page is not ready'};
  const visible = await request('/native-host/visible');
  // Recheck after the asynchronous native UI-thread observation.
  if (visible.status === 204 && credentialsDocument(target) === doc && doc.documentElement?.dataset.ready === '1') {
    return {outcome: 'applied', reason: ''};
  }
  return {outcome: 'unavailable', reason: 'Panel window is unavailable'};
}

try {
  const response = await request('/native-host/bootstrap');
  if (!response.ok) throw new Error('Native instance is unavailable: bootstrap answered ' + response.status);
  // Issued callbacks retain their UI lifetime across input retirement. Their
  // final POST uses the original ticket/key and is never a new mediation call.
  const pending = new Set();
  try {
    for await (const event of incoming()) {
      const work = (async () => {
        let body;
        try {
          if (event.activation.verb !== 'open') throw new Error('Unknown Panel callback');
          body = native.toJson('HostActivationResult', await openCredentials());
        } catch { await callbackFault(event.id); return; }
        const answer = await request('/native-host/write?call=' + encodeURIComponent(event.id), {method: 'POST',
          headers: {'Content-Type': 'application/octet-stream'}, body});
        if (answer.status !== 204) throw new Error('Native callback retired');
      })();
      pending.add(work);
      work.finally(() => pending.delete(work)).catch(failed);
    }
  } finally {
    retire();
    await Promise.allSettled(pending);
  }
} catch (error) {
  // The ordinary content window remains user-owned.
  failed(error);
}
