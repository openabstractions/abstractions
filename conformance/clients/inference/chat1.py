"""A 0.9.0 application's chat@1 calls on the generated client, for the
consumers that prove the runtime still serves chat@1: stream() starts once
and yields each delta to the end delta, cancelling when the caller stops
early; complete() folds the part deltas by index."""
import abstraction.inference.api as api


def stream(chat, request):
    admission = chat.start(request)
    if admission.outcome != api.StartOutcome.ACCEPTED:
        yield api.Delta(sequence=0, kind=api.DeltaKind.END,
                        end=api.Reply(outcome=api.ReplyOutcome(admission.outcome.value), reason=admission.reason))
        return
    ended = False
    try:
        cursor = 0
        while True:
            page = chat.observe(admission.operation, cursor, 256, 65536, 25000)
            if page.outcome != api.PageOutcome.PAGE:
                raise RuntimeError("chat@1 observe " + page.outcome.value)
            for delta in page.deltas:
                if delta.kind == api.DeltaKind.END:
                    ended = True
                yield delta
            if page.at_end:
                ended = True
                return
            cursor = page.next
    finally:
        if not ended:
            chat.cancel(admission.operation)


def complete(chat, request):
    parts, end = {}, None
    for delta in stream(chat, request):
        if delta.kind == api.DeltaKind.PART and delta.part is not None:
            if delta.index in parts:
                parts[delta.index].text += delta.part.text
                parts[delta.index].arguments += delta.part.arguments
            else:
                parts[delta.index] = delta.part
        elif delta.kind == api.DeltaKind.END:
            end = delta.end
    if end is None:
        raise RuntimeError("chat@1: no end delta")
    end.message = api.Message(role=api.Role.ASSISTANT, parts=[parts[i] for i in sorted(parts)])
    return end
