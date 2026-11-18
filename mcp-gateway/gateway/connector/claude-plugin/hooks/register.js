// Native mods API only. The existing kept MCP helper owns authority and inbox.
const server = 'OpenAbstractions';
// Projected from OA's private C1 receipts when the owned module is installed.
// A loaded module receives changes when Claude reloads plugins or reopens.
const backgroundDisabled = {messages: false, asks: false};
const watchTool = 'mcp__OpenAbstractions__oa_messages_watch';
const waitTool = 'mcp__OpenAbstractions__oa_messages_wait';
const readTool = 'mcp__OpenAbstractions__oa_messages_read';
const chatReadTools = [waitTool, readTool, watchTool, 'mcp__OpenAbstractions__oa_messages_inbox_open'];
const subagentReadRefusal = "This subagent can't read the chat's OpenAbstractions messages. Only the main chat reads them; report back to the main chat.";
const sessionStartTool = 'oa_claude_session_start';
const sessionEndTool = 'oa_claude_session_end';
const backgroundWatchTool = 'oa_claude_watch_background';
// CLAUDE-SESSION-TOOLS-HIDDEN: only this Mod starts and ends the chat's
// receiving, through $.mcp.call. A model or subagent that could call these
// tools could read the child_instance from a start and end the chat's
// receiving with it, so no model loop is offered them and a call is refused.
const hostOnlyTools = [sessionStartTool, sessionEndTool, backgroundWatchTool].map(name => 'mcp__' + server + '__' + name);
// The session tools under any server name: a second registration of the
// gateway shows them as mcp__<other>__oa_claude_session_* (security review
// CLAUDE-SESSION-TOOLS-HIDDEN 2026-11-28, finding 1).
const hostOnlyTool = tool => typeof tool === 'string' && /^mcp__.+__oa_claude_(?:session_(?:start|end)|watch_background)$/.test(tool);
const hostOnlyRefusal = "Only the OpenAbstractions plugin manages this chat's receiving.";
const wakePrompt = __OA_MESSAGES_WAKE_PROMPT__;
// ASK-R14: the fixed pointer for a question this chat's enrolled program may
// answer. It carries no question text, asker or ID.
const asksPointer = wakePrompt.asks;
const urgentWakeIntervalMs = 30000;
function validPointer(text, ticket) {
  if (typeof text !== 'string' || !validTicket(ticket) || text.length > 512) return false;
  // A pointer sent before the prefix read "OpenAbstractions: " reads as its current form.
  if (text.startsWith('OA: ')) text = 'OpenAbstractions: ' + text.slice(4);
  const render = value => value.replaceAll('{ticket}', ticket);
  if (ticket.length === 64) return text === render(wakePrompt.legacy);
  if ([wakePrompt.repeat, wakePrompt.anonymous, wakePrompt.read.anonymous, wakePrompt.wait.anonymous].some(value => text === render(value))) return true;
  // Both the oa_messages_wait and the oa_messages_read forms are accepted.
  return [wakePrompt.first, wakePrompt.read.first, wakePrompt.wait.first].some(first => {
    const [prefix, suffix] = render(first).split('{sender}');
    if (!text.startsWith(prefix) || !text.endsWith(suffix)) return false;
    const sender = text.slice(prefix.length, text.length - suffix.length);
    return sender.length > 0 && [...sender].length <= 32 && sender.trim() === sender && /^[\p{L}\p{N}\p{M} _-]+$/u.test(sender);
  });
}
function validTicket(ticket) { return typeof ticket === 'string' && /^(?:[0-9a-f]{8}|[0-9a-f]{64})$/.test(ticket); }

function cancelTimer(state) {
  try { state.timer?.cancel(); } catch { /* The state fence still owns late work. */ }
  state.timer = null;
}
function close(state) {
  if (!state) return;
  state.closed = true;
  cancelTimer(state);
}
function nativeBindingMetadata(binding) {
  return typeof binding?.child_instance === 'string' && binding.child_instance.length > 0 && binding.child_instance.length <= 64 &&
      typeof binding?.session_id === 'string' && binding.session_id.length > 0 && binding.session_id.length <= 256;
}
// Classic events carry the current permission_mode. Missing host APIs or an
// unknown mode leave cold start unavailable; live receiving still works.
async function hostLaunchFacts($, event) {
  if (event.permission_mode === undefined) return undefined;
  const modes = {plan:'plan', default:'default', acceptEdits:'accept_edits'};
  const mode = typeof event.permission_mode === 'string' && Object.hasOwn(modes, event.permission_mode) ? modes[event.permission_mode] : '';
  if (!mode) return null;
  try {
    const cwd = await $.session.cwd(), surfaces = await $.session.surfaces();
    const origin = surfaces[0] === 'desktop' ? 'desktop' : surfaces[0] === 'terminal' ? 'cli' : '';
    if (!origin || typeof cwd !== 'string' || !cwd || cwd.length > 4096) return null;
    return {cwd, origin, mode};
  } catch { return null; }
}
// AB-1s F2: a model calls the same listed tools. OA honors turn signals and
// wake reservations only with the key this Mod registered on the child's
// start; an older child refuses the unknown field until it advertises it.
// A replaced attempt can resume at any await: it writes no key, and the key
// read back after the write is the one every attempt of the session uses.
async function adapterKey($, session, current = () => true) {
  const name = 'oa.messages.adapter.v1:' + JSON.stringify([session]);
  try { const kept = await $.store.get(name); if (/^[0-9a-f]{32}$/.test(kept)) return {key: kept, on: false}; } catch {}
  const bytes = new Uint8Array(16);
  // Claude loads hook modules in its restricted JavaScript environment.
  // Its loader rejects dynamic imports before any session event can run.
  try { globalThis.crypto.getRandomValues(bytes); } catch { throw terminal('OA adapter key needs a secure random source'); }
  const key = [...bytes].map(b => b.toString(16).padStart(2, '0')).join('');
  if (!current()) return null;
  try { await $.store.set(name, key); } catch { throw terminal('OA adapter key could not be stored'); }
  let kept = key;
  try { const read = await $.store.get(name); if (/^[0-9a-f]{32}$/.test(read)) kept = read; } catch {}
  return {key: kept, on: false};
}
const keyed = adapter => adapter?.on ? {adapter_key: adapter.key} : {};
async function startNativeBinding($, session, title, launchFacts, adapter, current) {
  const plain = {chat_title:title};
  let binding = await $.mcp.call(server, sessionStartTool, {...plain, ...keyed(adapter)});
  let observed;
  try { observed = JSON.parse(binding?.content?.[0]?.text); } catch {}
  const present = adapter && !adapter.on && observed?.adapter === 'supported';
  if (adapter) adapter.on = observed?.adapter === 'accepted';
  if (!binding?.isError && observed?.session_id === session && await $.session.id() === session && current()) {
    const launch = observed?.launch_facts === 'supported' ? launchFacts() : undefined;
    if (launch !== undefined || present) {
      binding = await $.mcp.call(server, sessionStartTool, {...plain, ...(launch !== undefined ? {launch} : {}), ...(present ? {adapter_key: adapter.key} : keyed(adapter))});
      try { observed = JSON.parse(binding?.content?.[0]?.text); } catch { observed = null; }
      if (adapter) adapter.on = observed?.adapter === 'accepted';
    }
  }
  // The latched key is the session's key, whatever a replaced attempt wrote.
  if (adapter?.on) { try { await $.store.set('oa.messages.adapter.v1:' + JSON.stringify([session]), adapter.key); } catch { /* The next rebind reads the store again. */ } }
  return {binding, observed};
}
// The Mod's adapter key binds end to the Mod: the child refuses an end
// without it once a key registered (security review 2026-11-28).
async function endNativeBinding($, binding, retire = false, adapter = null) {
  if (!nativeBindingMetadata(binding)) return false;
  try {
    const out = await $.mcp.call(server, sessionEndTool, {child_instance:binding.child_instance, session_id:binding.session_id, retire, ...keyed(adapter)});
    let result; try { result = JSON.parse(out?.content?.[0]?.text); } catch {}
    return !out?.isError && result?.outcome === (retire ? 'retired' : 'ended');
  } catch { return false; }
}
function terminal(message, health = 'stopped_protocol') {
  const error = new Error(message);
  error.terminal = true;
  error.health = health;
  return error;
}
// The host stops a hook's clock while a $ call runs, so an OA call inside a
// hook has no host bound (HookBudget). A hook that waits on OA waits at most
// what its own budget leaves, else the per-dispatch budget the host documents
// (HookBudget.ms), and then answers its fallback.
const hostHookBudgetMs = 10000;
function withinHookBudget($, budget, work, fallback) {
  const left = budget?.remainingMs;
  const ms = Number.isFinite(left) && left > 0 ? left : Number.isFinite(budget?.ms) && budget.ms > 0 ? budget.ms : hostHookBudgetMs;
  return new Promise((resolve, reject) => {
    let timer = null;
    const stop = () => { try { timer?.cancel(); } catch { /* The settled answer stands. */ } };
    try { timer = $.clock.after(Math.max(1, Math.ceil(ms)), () => resolve(fallback())); } catch { /* No clock: the work bounds itself. */ }
    Promise.resolve(work).then(value => { stop(); resolve(value); }, error => { stop(); reject(error); });
  });
}
const overBudget = what => () => Promise.reject(new Error(`OA ${what} did not answer within the hook's budget`));
function label(cwd) {
  if (typeof cwd !== 'string' || cwd.length > 32768) return 'Claude Code';
  const leaf = cwd.split(/[\\/]/).filter(Boolean).at(-1)?.replace(/[\u0000-\u001f\u007f]/g, '').trim();
  return leaf && !/^[A-Za-z]:$/.test(leaf) ? leaf.slice(0, 64) : 'Claude Code';
}
// Classic SessionStart and UserPromptSubmit carry the host's own session
// title. It names this chat in place of the folder label, which two chats in
// one project share.
function sessionTitle(event) {
  if (typeof event?.session_title !== 'string' || event.session_title.length > 32768) return '';
  const plain = [...event.session_title].map(c => { const n = c.codePointAt(0); return n < 0x20 || n >= 0x7f && n <= 0x9f || n >= 0x2028 && n <= 0x202e || n >= 0x2066 && n <= 0x2069 ? ' ' : c; }).join('').replace(/\s+/g, ' ').trim();
  return [...plain].slice(0, 64).join('').trim();
}
// The next observation's host correlation carries the new title to OA.
function relabel($, state, title) {
  if (!title || state.label === title) return;
  state.label = title;
  const shown = state.status;
  state.status = '';
  if (shown) status($, state, shown);
}
// The person's next message in the chat resumes background messages.
const pausedStatus = 'background messages paused; send any message in this chat to resume';
function status($, state, value) {
  if (state.status === value) return;
  state.status = value;
  try { $.ui.status(`OpenAbstractions (${state.label}): ${value}`); } catch { /* Local display supplies no admission. */ }
}
function arm($, state) {
  if (state.closed || state.paused || state.running || state.timer) return;
  try {
    state.timer = $.clock.after(state.retryDelay || 1000, () => {
      state.timer = null;
      void poll($, state);
    });
  } catch { status($, state, 'background messages unavailable'); close(state); }
}
function validWake(value) { return typeof value === "string" && new TextEncoder().encode(value).length <= 128 && !/[\u0000-\u001f\u007f-\u009f]/.test(value); }
function greaterWake(a, b) {
  const x = new TextEncoder().encode(a), y = new TextEncoder().encode(b);
  for (let n = 0; n < Math.min(x.length, y.length); n++) if (x[n] !== y[n]) return x[n] > y[n];
  return x.length > y.length;
}
// An Asks pointer the host did not confirm is offered again after a backoff
// of 5 to 30 seconds.
async function backoffSubmit($, state) {
  state.submitDelay = Math.min(30000, Math.max(5000, (state.submitDelay || 0) * 2));
  const now = await clockNow($);
  state.submitRetryAt = (now ?? 0) + state.submitDelay;
}
const submitWaiting = (state, now) => now !== null && now < (state.submitRetryAt || 0);
const unconfirmedStatus = 'background messages recovering: the wake prompt was not confirmed';
async function unconfirmedWake($, state, error) {
  logFailure($, error || new Error('OA wake prompt was not confirmed'));
  await backoffSubmit($, state);
  if (!state.closed && !state.paused) status($, state, unconfirmedStatus);
}
function result(raw, state) {
  if (raw?.isError) { state.healthSupported = false; return null; }
  if (!Array.isArray(raw?.content) || raw.content.length !== 1
    || raw.content[0]?.type !== 'text' || typeof raw.content[0].text !== 'string'
    || new TextEncoder().encode(raw.content[0].text).length > 4096) throw terminal('OA observation invalid: the reply is not one text item of at most 4096 bytes');
  let value;
  try { value = JSON.parse(raw.content[0].text); } catch { throw terminal('OA observation invalid: the reply is not JSON'); }
  // Capability advertisement is diagnostic only. It grants no authority and
  // avoids sending the optional input to an older helper's closed schema.
  if (value && !Array.isArray(value) && typeof value === 'object') state.healthSupported = value.health_supported === true;
  if (!value || Array.isArray(value) || typeof value !== 'object'
    || typeof value.outcome !== 'string' || typeof value.context !== 'string' || typeof value.revision !== 'string'
    || new TextEncoder().encode(value.revision).length > 128
    || !Number.isSafeInteger(value.pending_until_unix_ms) || value.pending_until_unix_ms < 0
    || ('reply_until_unix_ms' in value && (!Number.isSafeInteger(value.reply_until_unix_ms) || value.reply_until_unix_ms < 0))
    || ('reason' in value && (typeof value.reason !== 'string' || new TextEncoder().encode(value.reason).length > 128))
    || ('health_supported' in value && typeof value.health_supported !== 'boolean')
    || ['unread','pending_questions','oldest_unread_unix_ms'].some(key => key in value && (!Number.isSafeInteger(value[key]) || value[key] < 0))
    || [['awaited_replies',50],['waiting_asks',64],['answerable_asks',128]].some(([key,max]) => key in value && (!Number.isSafeInteger(value[key]) || value[key] < 0 || value[key] > max))
    || ('wake_ticket' in value && value.wake_ticket !== '' && !validTicket(value.wake_ticket))
    || ('asks_wake' in value && !validWake(value.asks_wake))
    || ('waiting_asks_wake' in value && !validWake(value.waiting_asks_wake))
    || ('oldest_asks_wake' in value && !validWake(value.oldest_asks_wake))
    || ('oldest_wake' in value && !validWake(value.oldest_wake))
    || ('wake_sender' in value && (typeof value.wake_sender !== 'string' || [...value.wake_sender].length > 32 || /[\p{Cc}\p{Cf}]/u.test(value.wake_sender)))
    || ('reply_only_sender' in value && (typeof value.reply_only_sender !== 'string' || [...value.reply_only_sender].length > 64 || /[\p{Cc}\p{Cf}]/u.test(value.reply_only_sender)))) throw terminal('OA observation invalid: a field has the wrong type or range');
  // Watch replies are additive. Older helpers have four core fields; newer
  // eligibility hints and unrelated future fields do not change their meaning.
  const replyUntil = value.reply_until_unix_ms ?? 0;
  if (value.outcome === 'unknown' || value.outcome === 'unavailable') {
    if (value.context !== '' || value.revision !== '' || value.pending_until_unix_ms !== 0 || replyUntil !== 0 || ('wake' in value && value.wake !== '') || (value.wake_ticket || '') !== '' || (value.asks_wake || '') !== ''
      || value.awaited_replies || value.waiting_asks || value.answerable_asks || value.waiting_asks_wake || value.oldest_wake || value.oldest_asks_wake) throw terminal(`OA observation invalid: an ${value.outcome} reply carries page fields`);
    return null;
  }
  if (value.outcome === 'forbidden') throw terminal('OA native admission refused', 'stopped_forbidden');
  if (value.outcome !== 'page' || !validWake(value.wake) || !/^(?:native-[0-9a-f]{32}|chat-[0-9a-f]{48})$/.test(value.context)) throw terminal('OA observation invalid: the page lacks a valid outcome, wake or context');
  if (value.oldest_wake && (!value.wake || greaterWake(value.oldest_wake,value.wake))) throw terminal('OA wake range invalid');
  if (value.oldest_asks_wake && (!value.asks_wake || greaterWake(value.oldest_asks_wake,value.asks_wake))) throw terminal('OA Asks wake range invalid');
  if (value.wake_pointer != null && (!value.wake_ticket || !validPointer(value.wake_pointer, value.wake_ticket))) throw terminal('OA wake pointer invalid');
  if ('peer_full_tools' in value && typeof value.peer_full_tools !== 'boolean') throw terminal('OA observation invalid: peer_full_tools is not a boolean');
  const wake = value.unread === 0 ? '' : value.wake;
  return {wake_sender: value.wake_sender || '', reply_only_sender: value.reply_only_sender || '', peer_full_tools: value.peer_full_tools === true, outcome: value.outcome, context: value.context, revision: value.revision, pending_until_unix_ms: value.pending_until_unix_ms, reply_until_unix_ms: replyUntil, wake, wake_ticket: value.wake_ticket || '', wake_pointer:value.wake_pointer || '', asks_wake:value.asks_wake || '', unread:value.unread, pending_questions:value.pending_questions, oldest_unread_unix_ms:value.oldest_unread_unix_ms,
    oldest_wake:value.oldest_wake, oldest_asks_wake:value.oldest_asks_wake, awaited_replies:value.awaited_replies, answerable_asks:value.answerable_asks, waiting_asks:value.waiting_asks, waiting_asks_wake:value.waiting_asks_wake};
}
async function reportHealth($, state, claim) {
  state.healthClaim = claim;
  if (!state.healthSupported || state.healthReported === claim || state.closed || state.paused) return;
  const current = async () => !state.closed && !state.paused && await $.session.id() === state.session;
  try {
    if (!await current()) return;
    const input = {revision: '', wait_ms: 0, health: claim};
    const approval = await $.tool.check({tool: watchTool, input});
    if (approval?.decision !== 'allow' || !await current()) return;
    // Same native tool, same connection, no target and no alternate transport.
    // Awaiting it preserves one controller; its native attempt is bounded.
    state.healthReported = claim;
    await $.mcp.call(server, 'oa_messages_watch', input);
  } catch { /* Best effort telemetry never supplies proof of OA status. */ }
}
// AB-1s 2026-11-09: end this chat's woken chain in OA; the next wake waits.
function signalTurn($, state, turn, admitted = null) {
  if (!state || state.closed || backgroundDisabled.messages || turn === 'person' && !state.adapter?.on) return;
  return state.turnSignal = (state.turnSignal || Promise.resolve()).then(async () => {
    try {
      if (admitted && !await admitted) return;
      if (turn === 'person' && !state.adapter?.on) return;
      const input = {revision: '', wait_ms: 0, turn, ...keyed(state.adapter)};
      if (await $.session.id() === state.session && (await $.tool.check({tool: watchTool, input}))?.decision === 'allow' && !state.closed) await $.mcp.call(server, 'oa_messages_watch', input);
    } catch { /* OA's lease ends it. */ }
  });
}
// Hold a joined composer submission until its matching completion. The
// admission result can arrive after the completion event. Several admitted
// prompts that joined the same turn need one signal.
function trackJoinedPersonTurn(state, id) {
  let turn = state.joinedPersonTurn;
  if (turn?.id !== id || !turn.pending && !turn.accepted) {
    turn = {id, pending: 0, accepted: false, completed: false};
    turn.admitted = new Promise(resolve => { turn.resolve = resolve; });
    state.joinedPersonTurn = turn;
  }
  turn.pending++;
  return turn;
}
function settleJoinedPersonTurn(turn, admitted) {
  turn.pending--;
  if (admitted) { turn.accepted = true; turn.resolve(true); }
  else if (!turn.pending) turn.resolve(false);
}
async function checkWatchPermission($, state, input) {
  // This native query executes nothing and opens no permission dialog.
  let decision;
  try { decision = (await $.tool.check({tool: watchTool, input}))?.decision; } catch { /* Unknown remains blocked. */ }
  if (state.closed || await $.session.id() !== state.session) throw terminal('OA session changed', 'stopped_context');
  if (decision === 'allow') return;
  status($, state, 'Messages need your OK. Allow them in OpenAbstractions Panel.');
  const error = new Error('OA watch permission unavailable');
  error.permission = true;
  throw error;
}
// Claude keeps every $.mcp.call as a row of the chat's data-flow ledger and
// replays the whole ledger when the chat resumes. On 2026-12-05 this Mod's
// calls were 180,000 of a 190,000-row ledger, and the replay held Claude's
// resume for 7.5 minutes. The child's binding is made once and reused while
// observations succeed and the title, launch facts and adapter it carried stay
// the same. A failed observation binds again first.
function bindingKey(state) { return JSON.stringify([state.label, state.launchFacts ?? null, state.adapter?.on === true]); }
async function observe($, state, wait, reservation = null, background = false) {
  try {
    const page = await observeOnce($, state, wait, reservation, background);
    state.boundKey = page.bindingKey;
    return page;
  } catch (error) { state.boundKey = ''; throw error; }
}
async function observeOnce($, state, wait, reservation = null, background = false) {
  if (backgroundDisabled.messages) { const error = new Error('OA Messages background disabled'); error.permission = true; throw error; }
  if (state.closed || await $.session.id() !== state.session) throw terminal('OA session changed', 'stopped_context');
  const key = bindingKey(state);
  const reused = state.boundKey && state.boundKey === key && nativeBindingMetadata(state.binding) && state.binding.session_id === state.session ? state.binding : null;
  let observed = reused;
  if (!reused) {
    // A replacement MCP child needs its own existing host correlation. Its
    // launch session must still match this Mod's conversation before Watch.
    let binding;
    ({binding, observed} = await startNativeBinding($, state.session, state.label, () => state.launchFacts, state.adapter, () => !state.closed));
    const currentSession = await $.session.id();
    if (observed?.session_id && observed.session_id !== currentSession) await endNativeBinding($, observed, true, state.adapter);
    if (state.closed || currentSession !== state.session) throw terminal('OA session changed', 'stopped_context');
    if (binding?.isError || observed?.outcome !== 'observed' || !nativeBindingMetadata(observed)) throw new Error('OA native admission suspended');
    if (observed?.session_id !== state.session) throw terminal('OA session changed', 'stopped_context');
  }
  const sameChild = state.binding?.child_instance === observed.child_instance;
  if (!sameChild) {
    state.healthReported = '';
    state.healthSupported = false;
  }
  state.binding = observed;
  const routeChanged = state.context && observed.context !== state.context;
  if (routeChanged && reservation) throw new Error('OA native inbox changed before wake reservation');
  const input = {revision: wait && !routeChanged ? state.revision : '', wait_ms: wait};
  if (reservation) { Object.assign(input, keyed(state.adapter)); input.reserve_wake = reservation.wake; }
  await checkWatchPermission($, state, input);
  // The installed Mod must still pass the ordinary Messages Watch permission.
  // Only this loop receives a private capability for the exact current child.
  const privateWatch = background && sameChild && !routeChanged && state.adapter.on && observed.background_watch === 'supported';
  const priorAsks = routeChanged ? '' : state.asks.wake || '', priorWaiting = routeChanged ? '' : state.asks.waitingWake || '';
  const value = privateWatch ? await $.mcp.call(server, backgroundWatchTool, {
    ...keyed(state.adapter), child_instance: observed.child_instance, session_id: state.session,
    revision: input.revision, asks_wake: priorAsks, waiting_asks_wake: priorWaiting,
  }) : await $.mcp.call(server, 'oa_messages_watch', input);
  if (state.closed || await $.session.id() !== state.session) throw terminal('OA session changed', 'stopped_context');
  if (privateWatch) {
    await checkWatchPermission($, state, input);
    if (state.binding?.child_instance !== observed.child_instance) throw new Error('OA native child changed during observation');
  }
  const page = result(value, state);
  if (!page) throw new Error('OA native admission suspended');
  if (observed.context !== page.context) {
    // A reused binding may name a child or inbox the host has since replaced:
    // the next observation binds again.
    if (reused) throw new Error('OA native inbox changed since the binding');
    const latest = (await startNativeBinding($, state.session, state.label, () => state.launchFacts, state.adapter, () => !state.closed)).observed;
    if (latest?.outcome === 'observed' && latest.child_instance === observed.child_instance &&
        latest.session_id === state.session && latest.context === page.context && !state.closed) {
      throw new Error('OA native inbox changed during observation');
    }
    // The conversation is still this Mod's: the next observation binds again.
    throw new Error('OA native host binding and watch disagree');
  }
  page.bindingKey = key;
  page.backgroundChanged = privateWatch && (page.revision !== input.revision ||
    page.asks_wake !== priorAsks || (page.waiting_asks_wake || '') !== priorWaiting);
  if (state.context && page.context !== state.context) {
    // The same host conversation was confirmed above. Observation state
    // belongs to the new native owner, never the old context.
    state.revision = '';
    state.hinted = '';
    state.healthReported = '';
    state.asks.deliveredWake = '';
    state.asks.high = '';
    state.asks.hintedThisTurn = false;
    state.asks.waitingDelivered = '';
  }
  if (page.answerable_asks === 0 || page.oldest_asks_wake && greaterWake(page.oldest_asks_wake, state.asks.deliveredWake)) {
    state.asks.deliveredWake = '';
    state.asks.hintedThisTurn = false;
  }
  state.context = page.context;
  state.recoverUntil = 0;
  state.retryDelay = 0;
  state.revision = page.revision;
  state.pendingUntil = Math.max(page.pending_until_unix_ms, page.reply_until_unix_ms);
  state.wake = page.wake;
  state.asks.wake = page.asks_wake;
  state.asks.waitingWake = page.waiting_asks_wake || '';
  await reportHealth($, state, 'watching');
  if (state.closed || await $.session.id() !== state.session) throw terminal('OA session changed', 'stopped_context');
  status($, state, 'background messages ready');
  return page;
}
// Only a refused admission and a changed conversation stop the observer. A
// malformed or unexpected reply is retried with backoff (918e3fd640: one bad
// reply stopped Background Messages until the person typed). A reply that
// fails the protocol's checks is explained: the status line and the debug log
// name the check it failed.
function stops(error) { return error?.terminal && (error.health === 'stopped_forbidden' || error.health === 'stopped_context'); }
function logFailure($, error) {
  try { $.ui.log(`OpenAbstractions background messages: ${String(error?.message || error).slice(0, 200)}`, {to: 'debug'}); } catch { /* Logging supplies no admission. */ }
}
async function failedObservation($, state, error) {
  if (state.closed) return;
  if (error?.permission) return;
  logFailure($, error);
  if (stops(error)) {
    // Another window, a newer session or a refusal took the chat: it waits
    // for the person's prompt and never takes the chat back by itself.
    if (state.custody?.state === state) state.custody.quiet = true;
    await reportHealth($, state, error.health);
    if (!state.closed) status($, state, `background messages stopped: ${error.health}; OpenAbstractions status unconfirmed`);
    close(state); return;
  }
  let now;
  try { now = await $.clock.now(); } catch { now = 1; }
  if (!state.recoverUntil) state.recoverUntil = now;
  state.retryDelay = Math.min(30000, Math.max(1000, (state.retryDelay || 500) * 2));
  await reportHealth($, state, 'recovering');
  if (state.closed || state.paused) return;
  status($, state, error?.terminal && error.health === 'stopped_protocol'
    ? `background messages recovering: ${String(error.message).slice(0, 120)}` : 'background messages recovering');
}
// ASK-R14: the chat's own Messages watch carries asks_wake, the ordered key
// of the questions and shared choices this connection's enrolled program may
// answer now. A greater key wakes an idle chat once with the fixed pointer;
// the model then lists and answers through responder@1.
async function wakeAsks($, state) {
  if (backgroundDisabled.asks || backgroundDisabled.messages || state.closed || state.paused || !state.idle || state.waking || state.asks.waking
    || state.submission.state || !state.asks.wake || !greaterWake(state.asks.wake, state.asks.high)) return;
  state.asks.waking = true;
  try {
    const page = await observe($, state, 0);
    const key = page.asks_wake, prior = state.asks.high;
    if (state.closed || state.paused || !state.idle || state.waking || state.asks.deliveredWake || !key || !greaterWake(key, prior) || state.submission.state) return;
    if (submitWaiting(state, await clockNow($))) return;
    state.submission.state = state;
    state.asks.high = key; state.asks.submitting = true;
    state.deliveryUnknown = false;
    try {
      const sent = await $.prompt.submit({text: asksPointer});
      if (sent?.drop) {
        // A returned drop proves no submission; the next idle tries again.
        state.asks.high = prior;
        if (state.deliveryUnknown) await unconfirmedWake($, state);
        else if (String(sent.drop).includes('stopped') || String(sent.drop).includes('removed from the queue')) { state.paused = true; status($, state, pausedStatus); }
      } else if (typeof sent?.text !== 'string') {
        // An answered question leaves the Asks key; an open one wakes again.
        state.asks.high = prior;
        await unconfirmedWake($, state);
      } else {
        state.submitDelay = 0;
        if (page.answerable_asks > 0 || page.waiting_asks > 0) {
          state.asks.deliveredWake = key;
          state.asks.waitingDelivered = page.waiting_asks_wake || state.asks.waitingDelivered;
        }
      }
    } catch (error) { state.asks.high = prior; await unconfirmedWake($, state, error); }
    finally { state.asks.submitting = false; state.submission.state = null; }
  } catch (error) { await failedObservation($, state, error); }
  finally { state.asks.waking = false; }
}
// The runtime decides each wake (architect ruling 2026-12-12, messaging
// record). It offers a wake key only for a message newer than the chat's
// last wake and records the wake when this Mod reserves it, so this Mod keeps
// no high-water mark, held pointer or drop record. A pointer the host did not
// take leaves its message for the chat's next turn.
async function wake($, state, turnEnded = false) {
  if (state.closed || state.paused || state.waking || !state.idle || !state.wake && !turnEnded) return;
  state.waking = true;
  try {
    if (state.turnSignal) await state.turnSignal;
    let page = await observe($, state, 0);
    if (state.closed || state.paused || !state.idle || !page.wake || state.submission.state) return;
    page = await observe($, state, 0, {wake: page.wake});
    if (!validTicket(page.wake_ticket)) return;
    if (!validPointer(page.wake_pointer, page.wake_ticket)) throw terminal('OA reserved pointer missing');
    if (state.closed || state.paused || !state.idle) return;
    state.ticket = page.wake_ticket;
    state.pointerText = page.wake_pointer;
    state.pointerSender = {context: page.context, reply_only_sender: page.reply_only_sender, wake_sender: page.wake_sender, peer_full_tools: page.peer_full_tools};
    state.submission.state = state;
    state.deliveryUnknown = false;
    state.submitting = true;
    try {
      const sent = await $.prompt.submit({text: state.pointerText});
      if (sent?.drop && !state.deliveryUnknown && (String(sent.drop).includes('stopped') || String(sent.drop).includes('removed from the queue'))) {
        state.paused = true;
        status($, state, pausedStatus);
      } else if (sent?.drop || typeof sent?.text !== 'string') logFailure($, new Error('OA wake prompt was not confirmed; the message waits for the next turn'));
    } catch (error) {
      logFailure($, error);
    } finally { state.submitting = false; state.ticket = null; state.pointerSender = null; state.submission.state = null; }
  } catch (error) { await failedObservation($, state, error); }
  finally {
    state.waking = false;
    if (state.submission.state === state && !state.submitting) state.submission.state = null;
  }
}
// OA reports a receiver as watching only while its Wait is open. A Wait that
// held at least a second starts the next one at once, so the watch has no
// timer gap; an immediate answer keeps the timer, which bounds the loop.
const heldWaitMs = 1000;
async function clockNow($) { try { return await $.clock.now(); } catch { return null; } }
async function poll($, state) {
  if (state.closed || state.paused || state.running) return;
  state.running = true;
  let held = false;
  try {
    if (!backgroundDisabled.messages) {
      const started = await clockNow($);
      const page = await observe($, state, 25000, null, true);
      const ended = started === null ? null : await clockNow($);
      held = page.backgroundChanged || ended !== null && ended - started >= heldWaitMs;
      await wake($, state);
      await wakeAsks($, state);
    }
  } catch (error) { await failedObservation($, state, error); }
  finally {
    state.running = false;
    if (held && !state.retryDelay && !state.closed && !state.paused && !state.timer) void poll($, state);
    else arm($, state);
  }
}

const startupDeadlineMs = 5000;
async function initialize($, event, custody) {
  const prior = custody.identifying;
  close(prior);
  let settle, expire;
  const attempt = custody.identifying = {session: null, event, closed: false, timer: null,
    settled: new Promise(resolve => { settle = resolve; }), lapsed: new Promise(resolve => { expire = resolve; })};
  if (prior?.expired && !prior.done) attempt.replaced = prior;
  const current = () => !attempt.closed && (custody.identifying === attempt || custody.pending === attempt);
  const unavailable = error => {
    logFailure($, error);
    if (!custody.state || custody.state.closed) status($, {label: sessionTitle(attempt.event) || label(attempt.event.cwd)}, 'background messages unavailable');
  };
  try {
    // The deadline ends only the session start's wait for this attempt. The
    // attempt keeps going: the helper's connection can come up later.
    attempt.timer = $.clock.after(startupDeadlineMs, () => {
      if (!current()) return;
      attempt.expired = true;
      expire();
      unavailable(new Error('OA background startup did not answer before its deadline; still connecting'));
    });
    const session = await $.session.id();
    if (!current() || typeof session !== 'string' || !session || session.length > 256) return;
    if (custody.pending?.session === session && !custody.pending.expired) {
      // The binding slot belongs to the attempt while its host call can
      // still answer within the session start's deadline.
      custody.pending.event = {...custody.pending.event, ...event};
      return;
    }
    if (custody.pending?.session === session) {
      // A host call that missed its deadline may never settle. This attempt
      // replaces it. The adapter key is kept per session, so both attempts
      // carry the same key, and a late reply of the replaced one ends its child.
      logFailure($, new Error('OA background startup: a new attempt replaces one whose session start did not answer before its deadline'));
      attempt.event = {...custody.pending.event, ...event};
      attempt.replaced = custody.pending;
    }
    custody.identifying = null;
    close(custody.pending);
    attempt.session = session;
    custody.pending = attempt;
    const state = custody.state;
    if (state?.session !== session) {
      close(state);
      custody.state = null;
    }
    let factsEvent, launchFacts;
    do {
      factsEvent = attempt.event;
      launchFacts = await hostLaunchFacts($, factsEvent);
    } while (current() && factsEvent !== attempt.event);
    if (!current()) return;
    if (custody.state && !custody.state.closed) {
      if (launchFacts !== undefined) custody.state.launchFacts = launchFacts;
      relabel($, custody.state, sessionTitle(attempt.event));
      return;
    }
    const adapter = await adapterKey($, session, current);
    if (!adapter || !current() || await $.session.id() !== session || !current()) return;
    const title = sessionTitle(attempt.event) || label(attempt.event.cwd);
    // A newer host mode invalidates facts prepared while the adapter loaded.
    const currentLaunchFacts = () => factsEvent.permission_mode === attempt.event.permission_mode ? launchFacts : null;
    let observed, failure;
    try {
      ({observed} = await startNativeBinding($, session, title, currentLaunchFacts, adapter, current));
    } catch (error) { failure = error; }
    const currentSession = await $.session.id();
    if (observed?.session_id && observed.session_id !== currentSession) {
      await endNativeBinding($, observed, true, adapter);
      return;
    }
    if (!current() || currentSession !== session) {
      // A late reply after the attempt was superseded or the session ended
      // left its child bound with no observer: end that binding.
      // The helper answers every start of one session with the same child
      // until that child ends, so the attempts that replaced this one settle
      // first and the late child is compared with the one the chat holds.
      // A newer attempt that missed its deadline too may never settle. This
      // answer shows the host answers again: one fresh attempt binds the
      // chat, and waiting ends when that one settles or misses its deadline.
      let fresh = false;
      for (let newer = custody.identifying || custody.pending; newer && newer !== attempt; newer = custody.identifying || custody.pending) {
        if (newer.expired) {
          if (fresh || observed?.outcome !== 'observed' || currentSession !== session) return;
          fresh = true;
          startBackground($, custody.facts || {}, custody);
          continue;
        }
        await Promise.race([newer.settled, newer.lapsed]);
      }
      if (observed?.outcome === 'observed' && custody.state?.binding?.child_instance !== observed.child_instance) {
        await endNativeBinding($, observed, false, adapter);
      }
      return;
    }
    const live = custody.state = {session, binding:observed, launchFacts:currentLaunchFacts(), adapter, submission: custody.submission, label: title, status: '', context: '', revision: '', hinted: '', wake: '', pendingUntil: 0, recoverUntil: 0, pointerText:'', pointerSender: null,
      asks: {wake: '', waitingWake: '', high: '', deliveredWake: '', waitingDelivered: '', waking: false, submitting: false},
      lastUrgent: -Infinity,
      custody, idle: custody.idle, closed: false, paused: custody.paused, running: false, waking: false, submitting: false, deliveryUnknown: false, submitDelay: 0, submitRetryAt: 0, timer: null};
    relabel($, live, sessionTitle(attempt.event));
    if (failure) { logFailure($, failure); status($, live, 'background messages unavailable'); }
    if (custody.retry) { try { custody.retry.timer?.cancel?.(); } catch { /* A fired timer has nothing to cancel. */ } custody.retry = null; }
    arm($, live);
  } catch (error) {
    if (current()) { unavailable(error); retryUnbound($, custody); }
  } finally {
    close(attempt);
    if (custody.identifying === attempt) custody.identifying = null;
    if (custody.pending === attempt) custody.pending = null;
    attempt.done = true;
    settle();
  }
}

// An unbound chat binds again on the helper's connection coming up, which
// the host shows by offering or calling an OA tool, and on a backoff of one
// to thirty seconds. The backoff runs only while the chat is unbound and
// stops once it binds, so an idle bound chat has no timer.
function unbound(custody) {
  return (!custody.state || custody.state.closed) && !(custody.identifying && !custody.identifying.expired) && !(custody.pending && !custody.pending.expired);
}
function hostSettlesNothing(custody) {
  const latest = custody.identifying || custody.pending;
  return !!(latest?.expired && latest.replaced && !latest.replaced.done);
}
function retryUnbound($, custody) {
  if (custody.retry?.timer || custody.quiet || !unbound(custody)) return;
  // A host that settles no call gets no further attempt from the backoff: a
  // prompt or an offered or called OA tool starts the next one.
  if (hostSettlesNothing(custody)) return;
  const delay = custody.retry = {timer: null, ms: Math.min(30000, Math.max(1000, (custody.retry?.ms || 500) * 2))};
  try {
    delay.timer = $.clock.after(delay.ms, () => {
      delay.timer = null;
      if (unbound(custody) && !hostSettlesNothing(custody)) startBackground($, custody.facts || {}, custody);
    });
  } catch { delay.timer = null; }
}
// A chat that never bound, or whose binding was lost because OpenAbstractions
// stopped, restarted or was updated, binds again here. A chat another window,
// a newer session or a refusal took waits for the person's prompt.
function bindIfUnbound($, custody, tool) {
  if (typeof tool !== 'string' || !tool.startsWith(ownTool) || custody.quiet) return;
  const state = custody.state;
  if (state && !state.closed && (!state.context || state.recoverUntil) && state.timer && !state.running && !state.paused) {
    // A recovering chat tries now instead of at its backoff.
    cancelTimer(state);
    void poll($, state);
    return;
  }
  if (unbound(custody)) startBackground($, custody.facts || {}, custody);
}

function startBackground($, event, custody) {
  if (backgroundDisabled.messages && backgroundDisabled.asks) return;
  // New permission facts must be verified before another attempt carries them.
  if (event.permission_mode !== undefined && custody.state) custody.state.launchFacts = null;
  // The detached work needs host metadata only. Keep prompt content out of it.
  const facts = {};
  for (const name of ['cwd', 'session_title', 'permission_mode']) {
    if (event[name] !== undefined) facts[name] = event[name];
  }
  custody.facts = {...custody.facts, ...facts};
  void initialize($, custody.facts, custody);
}

// The hooks ask the runtime at hook time and keep no copy of the count
// (architect ruling 2026-12-12, messaging record): the count is the length
// of the page the chat's next Wait returns.
// What a hint was given for: the inbox revision and the Asks keys.
const hintKey = (revision, asksWake, waitingWake) => JSON.stringify([revision || '', asksWake || '', waitingWake || '']);
const stateHintKey = state => hintKey(state.revision, state.asks.wake, state.asks.waitingWake);
const pageHintKey = page => hintKey(page.revision, page.asks_wake, page.waiting_asks_wake);
// Hooks that run together share one observation.
function hookPage($, state, budget) {
  state.hookFlight ??= withinHookBudget($, budget, observe($, state, 0), overBudget('inbox observation'))
    .catch(async error => { await failedObservation($, state, error); return null; })
    .finally(() => { state.hookFlight = null; });
  return state.hookFlight;
}
async function lifecycle($, event, next, custody) {
  // The person's prompt or a new session start may bind a quiet chat again.
  custody.quiet = false;
  const state = custody.state;
  const admitted = next(event);
  startBackground($, event, custody);
  const result = await admitted;
  if (!state?.context || state !== custody.state || state.closed || state.paused || event.session_id !== state.session || event.agent_id ||
      result?.block || result?.preventContinuation) return result;
  const page = await hookPage($, state, next.budget);
  if (!page || state !== custody.state || state.closed || page.context !== state.context || !(page.unread > 0) || page.pending_questions === undefined) return result;
  state.hinted = pageHintKey(page);
  return withWakeContext(result, inboxSummary(page));
}

function inboxSummary(page) {
  return wakePrompt.summary.replaceAll('{unread}', String(page.unread)).replaceAll('{pending_questions}', String(page.pending_questions));
}

function withWakeContext(admitted, hint) {
  return {...admitted, additionalContext:[...(admitted?.additionalContext || []),hint]};
}

// A tool completion asks the runtime only when the background watch saw the
// inbox change since the last hint. A page already hinted is not hinted again.
function wakeContext(state, page, now, afterWait) {
  if (!page || page.context !== state.context || pageHintKey(page) === state.hinted) return '';
  const messages = !afterWait && !!page.wake && !state.asks.hintedThisTurn;
  const urgentReplies = messages && page.awaited_replies > 0;
  const asksEligible = !backgroundDisabled.asks && !state.asks.deliveredWake;
  const urgentAsks = asksEligible && !!page.asks_wake && page.waiting_asks > 0 && greaterWake(page.waiting_asks_wake || '', state.asks.waitingDelivered);
  const asks = urgentAsks || asksEligible && greaterWake(page.asks_wake, state.asks.high);
  const urgentAllowed = now !== null && now - state.lastUrgent >= urgentWakeIntervalMs;
  if ((urgentReplies || urgentAsks) && !urgentAllowed) return '';
  if (!afterWait) state.hinted = pageHintKey(page);
  const hints = [];
  if (messages && (urgentReplies || page.unread > 0 && page.pending_questions !== undefined)) {
    hints.push(urgentReplies ? wakePrompt.awaited_replies.replaceAll('{awaited_replies}', String(page.awaited_replies)) : inboxSummary(page));
  }
  if (asks && (urgentAsks || page.answerable_asks > 0)) {
    state.asks.deliveredWake = page.asks_wake;
    state.asks.hintedThisTurn = true;
    if (urgentAsks) state.asks.waitingDelivered = page.waiting_asks_wake;
    hints.push(urgentAsks ? wakePrompt.waiting_asks.replaceAll('{waiting_asks}', String(page.waiting_asks))
      : wakePrompt.answerable_asks.replaceAll('{answerable_asks}', String(page.answerable_asks)));
  }
  if (urgentReplies || urgentAsks) state.lastUrgent = now;
  return hints.join(' ');
}

// In a catch handler next returns its held result when the hook already
// forwarded. An unforwarded OA pointer must retain the native validation gate.
function recoverGatingHook(event, next, pointerGate = false) {
  if (next.called) return next(event);
  if (pointerGate && event.origin?.kind === 'plugin' && event.origin.name === 'openabstractions') return {drop: 'OA wake validation unavailable'};
  return next(event);
}

// S5 architect ruling 2026-11-22: a turn OA's wake pointer started is
// reply-only until the person allows more. It may read the message and reply
// in that thread, read, list and search files inside the chat's working
// directory, and use OA's read-only tools. OA itself refuses OA tools that
// change anything and a reply outside the woken thread. The person's next
// prompt in this chat ends the mark; typed while the woken turn runs, it ends
// the mark when that turn completes.
const ownTool = 'mcp__OpenAbstractions__';
// The Mod's own oa_claude_session_start and _end go through $.mcp.call and
// raise no tool.call; the model gets neither in a reply-only turn.
const replyOnlyOATools = new Set(['oa_messages_wait', 'oa_messages_read', 'oa_messages_reply', 'oa_messages_send', 'oa_messages_prepare', 'oa_messages_request_full_tools', 'oa_messages_watch', 'oa_messages_inbox_open', 'oa_messages_inboxes_list',
  'oa_models_list', 'oa_applications_list', 'oa_applications_describe', 'oa_applications_commands_list',
  'oa_applications_enrollment_read', 'oa_applications_command_call', 'oa_api_describe', 'oa_api_read', 'oa_inference_job_status', 'oa_inference_job_diagnose',
  'oa_jobs_follow', 'oa_asks_watch', 'oa_asks_list_answerable', 'oa_asks_list_choices']);
const asksAnsweringTool = tool => typeof tool === 'string' && /^mcp__.+__oa_asks_(?:request_answering|answer(?:_choice)?)$/.test(tool);
const asksAnsweringRefusal = "This chat can't answer questions after a message from another agent. The question stays open for you.";
// The boundary is what this Mod knows for certain (coordinator decision,
// 2026-11-22): a turn is reply-only exactly when this Mod submitted its
// prompt as a validated wake pointer, the ticket it reserved and the pointer
// text it holds for that ticket. Every other prompt that enters, whatever its
// origin or text, is a normal turn and ends the mark; delivered into a
// running woken turn, it ends the mark when that turn completes.
async function endMarkFor($, custody, event, admitted, markAtPrompt, current, joined = null) {
  if (typeof admitted?.text !== 'string' || admitted.drop) return false;
  const {mark, value} = await markAtPrompt;
  let session;
  try { session = await $.session.id(); } catch { return false; }
  if (!current() || session !== mark.session || custody.mark !== mark || mark.value !== value) return false;
  if (value) {
    if (event.turnId === undefined || joined?.completed) { mark.value = null; mark.ends = false; mark.endsAfter = undefined; }
    else { mark.ends = true; mark.endsAfter = event.turnId; }
    const updated = mark.value;
    await keepMark($, mark);
    return current() && custody.mark === mark && (mark.value === updated || joined?.completed && mark.value === null);
  }
  return true;
}
function replyOnlyReason(sender) {
  return `This turn was started by a message from ${sender || 'another agent'}. Ask the person to allow more for this conversation. Call oa_messages_request_full_tools to ask.`;
}
const broadRootReason = ' File reads are off because this chat\'s folder is a whole drive or a home folder.';
// A drive or file-system root, or a profile folder, is no project: reading
// "inside" it reaches the person's other files.
function broadRoot(root) {
  const win = root.replaceAll('/', '\\');
  return root === '' || root === '/' || /^[a-z]:\\?$/i.test(win) || /^[a-z]:\\users\\[^\\]+$/i.test(win) || /^\/(Users|home)\/[^/]+$/.test(root);
}
// A glob may not climb out of or start outside the searched folder.
function relativeGlob(value) {
  return value === undefined || typeof value === 'string' && value.length <= 4096 && !value.includes(':') && !/(?:^|[{,])\s*[\\/~]/.test(value) && !value.split(/[\\/{},]/).some(part => part.trim() === '..');
}
// Where the path lands, resolved by the host, or undefined.
async function landed($, path) {
  if (typeof path !== 'string' || !path || path.length > 4096 || /^[A-Za-z]:(?![\\/])/.test(path) || /^[\\/][\\/]/.test(path)) return undefined;
  try { return (await $.fs.stat(path, {resolve: true}))?.realPath; } catch { return undefined; }
}
async function insideRoot($, mark, path) {
  if (!mark.root) {
    const root = typeof mark.cwd === 'string' ? await landed($, mark.cwd) : undefined;
    if (typeof root !== 'string' || !root) return false;
    mark.root = root.replace(/[\\/]+$/, '');
  }
  if (broadRoot(mark.root)) { mark.broadRoot = true; return false; }
  const real = await landed($, path);
  if (typeof real !== 'string') return false;
  const fold = /^[A-Za-z]:/.test(mark.root) ? value => value.replaceAll('/', '\\').toLowerCase() : value => value;
  const root = fold(mark.root), at = fold(real);
  return at === root || at.startsWith(root + (root.includes('\\') ? '\\' : '/'));
}
// Whether a reply-only turn may make this call, before the person's pair rule.
async function replyOnlyAllows($, mark, e) {
  switch (e.tool) {
    case 'ToolSearch': return true;
    case 'Read': return await insideRoot($, mark, e.file_path);
    case 'Glob': return relativeGlob(e.pattern) && await insideRoot($, mark, e.path ?? mark.cwd);
    case 'Grep': return typeof e.pattern === 'string' && relativeGlob(e.glob) && await insideRoot($, mark, e.path ?? mark.cwd);
  }
  return typeof e.tool === 'string' && e.tool.startsWith(ownTool) && replyOnlyOATools.has(e.tool.slice(ownTool.length));
}
// The live answer through OA: whether the person allowed full tool use for
// every sender of this turn (the pair rule on the Panel's Permissions page).
async function peerFullTools($, state) {
  const input = {revision: '', wait_ms: 0};
  try {
    if ((await $.tool.check({tool: watchTool, input}))?.decision !== 'allow') return false;
    const out = await $.mcp.call(server, 'oa_messages_watch', input);
    if (out?.isError || typeof out?.content?.[0]?.text !== 'string' || out.content[0].text.length > 4096) return false;
    return JSON.parse(out.content[0].text)?.peer_full_tools === true;
  } catch { return false; }
}
// The mark outlives a reload of this module: it is kept per conversation in
// the plugin store. A store that cannot be read keeps the conversation
// reply-only until the person's next prompt.
const markKey = session => 'oa.messages.reply_only.v1:' + JSON.stringify([session ?? null]);
const markValue = (sender, cwd) => ({sender: typeof sender === 'string' ? sender : '', cwd: typeof cwd === 'string' && cwd ? cwd : null, root: '', full: false});
async function currentMark($, custody) {
  const epoch = custody.epoch;
  let session = null;
  try { session = await $.session.id(); } catch { /* One key for an unknown session. */ }
  if (custody.mark && custody.mark.session === session) return custody.mark;
  // One load per conversation: concurrent callers share its mark object.
  if (custody.markLoad?.session !== session || custody.markLoad?.epoch !== epoch) {
    const load = {session, epoch};
    custody.markLoad = load;
    load.promise = (async () => {
      let value = null, ends = false, endsAfter;
      try {
        const kept = await $.store.get(markKey(session));
        if (kept) { value = markValue(kept.sender, kept.cwd); ends = kept.ends === true; endsAfter = kept.endsAfter; }
      } catch { value = markValue('', null); }
      const mark = {session, value, ends, endsAfter};
      if (custody.epoch === epoch && custody.markLoad === load) custody.mark = mark;
      return mark;
    })();
  }
  return custody.markLoad.promise;
}
async function keepMark($, mark) {
  const value = mark.value ? {sender: mark.value.sender, cwd: mark.value.cwd, ends: mark.ends} : null;
  if (value && mark.endsAfter !== undefined) value.endsAfter = mark.endsAfter;
  const pending = (mark.saving || Promise.resolve()).then(async () => {
    try { await $.store.set(markKey(mark.session), value); } catch { /* The live mark still holds. */ }
  });
  mark.saving = pending;
  await pending;
}
async function replyOnlyTool($, custody, e, next, budget) {
  const kept = await currentMark($, custody), mark = kept.value;
  if (mark && asksAnsweringTool(e.tool)) return {deny: asksAnsweringRefusal};
  // A read may bring another sender's message, and the person may have
  // switched the pair off: full use is asked again after every read.
  if (mark && (e.tool === ownTool + 'oa_messages_wait' || e.tool === ownTool + 'oa_messages_read')) mark.full = false;
  if (!mark || mark.full || await replyOnlyAllows($, mark, e)) return next(e);
  if (await withinHookBudget($, budget, peerFullTools($, custody.state), () => false) && kept.value === mark) { mark.full = true; return next(e); }
  return {deny: replyOnlyReason(mark.sender) + (mark.broadRoot && ['Read', 'Glob', 'Grep'].includes(e.tool) ? broadRootReason : '')};
}

export function register(on) {
  // A queued pointer retains custody until its host call reconciles.
  const custody = {state: null, identifying: null, pending: null, epoch: 0, idle: true, paused: false, submission: {state: null}};
  on('session.start', ($, event, next) => {
    custody.quiet = false;
    const admitted = next(event);
    startBackground($, event, custody);
    return admitted;
  });
  // These in-process conversation changes end the old session without
  // reloading the mod or firing session.start again.
  on('classic.SessionStart', {source: ['startup', 'clear', 'resume', 'fork', 'compact']}, async ($, event, next) => {
    return lifecycle($, event, next, custody);
  }).catch(($, event, next) => recoverGatingHook(event, next));
  on('classic.UserPromptSubmit', async ($, event, next) => {
    return lifecycle($, event, next, custody);
  }).catch(($, event, next) => recoverGatingHook(event, next));
  on('classic.PostToolUse', async ($, event, next) => {
    const state = custody.state;
    const admitted = await next(event);
    if (!state?.context || admitted?.block || admitted?.preventContinuation || event.session_id !== state.session || event.agent_id
      || stateHintKey(state) === state.hinted || await $.session.id() !== state.session) return admitted;
    const now = await clockNow($);
    if (state.submission.state || state !== custody.state || state.closed || state.paused || state.idle) return admitted;
    const page = await hookPage($, state, next.budget);
    if (state.submission.state || state !== custody.state || state.closed || state.paused || state.idle) return admitted;
    const hint = wakeContext(state, page, now, event.tool_name === waitTool || event.tool_name === readTool);
    return hint ? withWakeContext(admitted, hint) : admitted;
  }).catch(($, event, next) => recoverGatingHook(event, next));
  // Subagents share the chat's OA helper, and the runtime keeps one read
  // position per inbox: a subagent's wait marked the chat's messages read
  // (2026-11-22). Only the main chat reads its inbox, as the Codex ruling of
  // 2026-11-22 holds for Codex threads.
  // The session tools are offered to no model loop, main or subagent. An
  // engine without tool.offer still refuses the call at tool.call below.
  try {
    on('tool.offer', ($, event, next) => { bindIfUnbound($, custody, event?.tool); return hostOnlyTool(event?.tool) ? {isOffered: false} : next(event); })
      .catch(($, event, next) => hostOnlyTool(event?.tool) ? {isOffered: false} : next(event));
  } catch { /* An engine that has no tool.offer event. */ }
  // S5: every tool call of a reply-only turn, subagents' included, is checked
  // before those. A guard that fails refuses the call while a mark stands.
  on('tool.call', ($, event, next) => replyOnlyTool($, custody, event, e => {
    if (hostOnlyTool(e.tool)) return {deny: hostOnlyRefusal};
    bindIfUnbound($, custody, e.tool);
    if (chatReadTools.includes(e.tool) && e.agentId !== undefined) return {deny: subagentReadRefusal};
    return next(e);
  }, next.budget)).catch(($, event, next) => hostOnlyTool(event.tool) ? {deny: hostOnlyRefusal}
    : next.called || custody.mark && !custody.mark.value ? next(event) : {deny: replyOnlyReason(custody.mark?.value?.sender)});
  on('session.end', async ($, event, next) => {
    custody.epoch++;
    if (custody.retry) { try { custody.retry.timer?.cancel?.(); } catch { /* A fired timer has nothing to cancel. */ } custody.retry = null; }
    close(custody.identifying);
    custody.identifying = null;
    close(custody.pending);
    custody.pending = null;
    custody.idle = true;
    custody.paused = false;
    const binding = custody.state?.binding, adapter = custody.state?.adapter;
    close(custody.state);
    if (binding) await withinHookBudget($, next.budget, endNativeBinding($, binding, false, adapter), () => false);
    try { $.ui.status(undefined); } catch { /* The session is already closed. */ }
    return next(event);
  });
  on('turn.start', ($, event, next) => {
    if (event.agentId === undefined) custody.idle = false;
    if (custody.state && event.agentId === undefined) {
      custody.state.idle = false;
      custody.state.asks.hintedThisTurn = false;
    }
    return next(event);
  });
  on('turn.complete', ($, event, next) => {
    if (event.agentId === undefined) {
      custody.idle = !event.isAborted;
      custody.paused = !!event.isAborted;
      // S5: the person typed during this woken turn; their turn is next.
      const end = mark => {
        if (mark.ends && (mark.endsAfter === undefined || mark.endsAfter === event.turnId)) {
          mark.value = null; mark.ends = false; mark.endsAfter = undefined;
          return keepMark($, mark);
        }
      };
      if (custody.mark) void end(custody.mark);
      else void currentMark($, custody).then(end);
    }
    if (custody.state && event.agentId === undefined) {
      const state = custody.state;
      state.idle = !event.isAborted;
      void signalTurn($, state, 'ended');
      const joined = state.joinedPersonTurn;
      if (joined && joined.id === event.turnId) {
        state.joinedPersonTurn = null;
        joined.completed = true;
        void signalTurn($, state, 'person', joined.admitted);
      }
      if (event.isAborted) { state.paused = true; status($, state, pausedStatus); cancelTimer(state); }
      else { void wake($, state, true).then(() => wakeAsks($, state)); arm($, state); }
    }
    return next(event);
  });
  on('prompt.submit', async ($, event, next) => {
    const invocation = custody.state;
    const epoch = custody.epoch;
    const currentPrompt = () => epoch === custody.epoch && invocation === custody.state;
    const captureMark = () => {
      const mark = custody.mark;
      return mark ? Promise.resolve({mark, value: mark.value}) : currentMark($, custody).then(mark => ({mark, value: mark.value}));
    };
    const composer = event.origin?.kind === 'composer';
    const joined = composer && event.turnId !== undefined && invocation?.adapter?.on
      ? trackJoinedPersonTurn(invocation, event.turnId) : null;
    let admittedPerson = false;
    try {
      if (event.origin?.kind === 'plugin' && event.origin.name === 'openabstractions') {
        const current = invocation;
        if (!current || custody.submission.state !== current) return {drop: 'OA wake belongs to an ended conversation'};
        // A delivery that threw has an unknown effect; its message waits for
        // the chat's next turn.
        const deliver = async () => {
          try { return await next(event); } catch (error) {
            current.deliveryUnknown = true;
            logFailure($, error);
            return {drop: 'OA wake validation unavailable'};
          }
        };
        if (event.text === asksPointer) {
          if (current.closed || current.paused || !current.idle || !current.asks.submitting || event.attachments?.length || event.context?.length) return {drop: 'OA Asks wake is no longer eligible'};
          let page;
          try { page = await withinHookBudget($, next.budget, observe($, current, 0), overBudget('Asks observation')); } catch (error) { await failedObservation($, current, error); await backoffSubmit($, current); return {drop: 'OA native session observation unavailable'}; }
          if (current !== custody.state || custody.submission.state !== current || current.closed || current.paused || !current.idle || !page.asks_wake || greaterWake(current.asks.high, page.asks_wake)) return {drop: 'OA Asks are no longer eligible'};
          // An Asks pointer is no peer wake: its turn is a normal one.
          const markAtPrompt = captureMark();
          const admitted = await deliver();
          await endMarkFor($, custody, event, admitted, markAtPrompt, currentPrompt);
          return admitted;
        }
        if (current.closed || current.paused || !current.idle || !current.submitting || !validTicket(current.ticket) || event.text !== current.pointerText
          || !current.pointerSender || event.attachments?.length || event.context?.length) return {drop: 'OA wake is no longer eligible'};
        // A pointer whose messages were read meanwhile, or whose chat
        // changed, starts no turn. The runtime answers at hook time.
        const sender = current.pointerSender;
        let page;
        try { page = await withinHookBudget($, next.budget, observe($, current, 0), overBudget('wake observation')); }
        catch (error) { await failedObservation($, current, error); return {drop: 'OA native session observation unavailable'}; }
        const now = await clockNow($);
        const waiting = 'unread' in page && page.unread !== undefined ? page.unread > 0
          : now !== null && (page.pending_until_unix_ms > now || page.reply_until_unix_ms > now);
        if (current !== custody.state || custody.submission.state !== current || page.context !== sender.context || !waiting) return {drop: 'OA incoming message is no longer eligible'};
        // S5: the turn this pointer starts is reply-only. The mark is set
        // before the turn can run and put back if nothing entered.
        const mark = await currentMark($, custody), prior = {value: mark.value, ends: mark.ends, endsAfter: mark.endsAfter};
        let cwd = null;
        try { cwd = await $.session.cwd(); } catch { /* No folder: file tools stay refused. */ }
        if (current !== custody.state || current.closed || current.paused || !current.idle) return {drop: 'OA wake belongs to an ended conversation'};
        // The refusal names the sender as OA's own refusal does (S5).
        mark.value = markValue(sender.reply_only_sender || sender.wake_sender, cwd);
        mark.value.full = sender.peer_full_tools;
        mark.ends = false;
        mark.endsAfter = undefined;
        await keepMark($, mark);
        const admitted = await deliver();
        // A proven drop entered nothing; an unknown delivery keeps the mark.
        if (admitted?.drop && !current.deliveryUnknown) { Object.assign(mark, prior); await keepMark($, mark); }
        return admitted;
      }
      const markAtPrompt = captureMark();
      const admitted = await next(event);
      // S5: a prompt this Mod did not submit as a wake pointer is a normal
      // turn, whatever its origin and text.
      const currentMarkAtAdmission = await endMarkFor($, custody, event, admitted, markAtPrompt, currentPrompt, joined);
      if (currentMarkAtAdmission && admitted.text.length > 0 && composer) {
        custody.paused = false;
        if (invocation && !invocation.closed) {
          admittedPerson = true;
          if (event.turnId === undefined) void signalTurn($, invocation, 'person');
          invocation.paused = false;
          arm($, invocation);
        }
      }
      return admitted;
    } catch (error) {
      if (event.origin?.kind === 'plugin' && event.origin.name === 'openabstractions') {
        // The pointer is refused; its message waits for the chat's next turn.
        if (invocation && invocation === custody.state) await failedObservation($, invocation, error);
        return {drop: 'OA wake validation unavailable'};
      }
      throw error;
    } finally {
      if (joined) settleJoinedPersonTurn(joined, admittedPerson);
    }
  }).catch(($, event, next) => recoverGatingHook(event, next, true));
}
