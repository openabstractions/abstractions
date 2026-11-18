// A 0.9.0 application's chat@1 calls on the generated client, for the
// consumers that prove the runtime still serves chat@1: stream() starts once
// and yields each delta to the end delta, cancelling when the caller leaves
// early; complete() folds the part deltas by index.
import {DeltaKind, PageOutcome, Role, StartOutcome} from '../../../openabstractions-flat/abstraction-inference/javascript/js/abstraction/inference/api/index.mjs';

export async function* stream(chat, request) {
  const admission = await chat.start(request);
  if (admission.outcome !== StartOutcome.Accepted) {
    yield {sequence: 0n, kind: DeltaKind.End, end: {outcome: admission.outcome, reason: admission.reason, message: {role: Role.Assistant, parts: []}}};
    return;
  }
  let ended = false;
  try {
    for (let cursor = 0n; ;) {
      const page = await chat.observe(admission.operation, cursor, 256n, 65536n, 25000n);
      if (page.outcome !== PageOutcome.Page) throw new Error(`chat@1 observe ${page.outcome}`);
      for (const delta of page.deltas) {
        if (delta.kind === DeltaKind.End) ended = true;
        yield delta;
      }
      if (page.atEnd) { ended = true; return; }
      cursor = page.next;
    }
  } finally {
    if (!ended) await chat.cancel(admission.operation).catch(() => undefined);
  }
}

export async function complete(chat, request) {
  const parts = new Map();
  let end = null;
  for await (const delta of stream(chat, request)) {
    if (delta.kind === DeltaKind.Part && delta.part) {
      const part = parts.get(delta.index);
      if (part) { part.text += delta.part.text; part.arguments += delta.part.arguments; } else parts.set(delta.index, {...delta.part});
    } else if (delta.kind === DeltaKind.End) end = delta.end;
  }
  if (!end) throw new Error('chat@1: no end delta');
  const order = [...parts.keys()].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return {...end, message: {role: Role.Assistant, parts: order.map((i) => parts.get(i))}};
}
