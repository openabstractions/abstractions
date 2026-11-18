"""Makes every case of abstraction-inference/testdata/short-calls.json through
the generated Python short calls (inference and asks) and embed@1 client at the stand-in's endpoint,
over the shared native abstraction_ipc library, and prints one CASE line per
case (the cases file's "about" says how).

    consumer.py <cases.json> <endpoint>

ABSTRACTION_IPC_LIBRARY names the shared library; PYTHONPATH holds the
identity, rights, job, inference and asks Python sources.
"""
import json
import sys
import threading

if len(sys.argv) != 3:
    print(__doc__)
    raise SystemExit(0 if sys.argv[1:] == ["--help"] else 2)

from abstraction.ipc import CANCELLED, FrameError, FrameTransport, Library
from abstraction.ipc.constants import IPC_TOO_LARGE
import abstraction.inference.api as api
from abstraction.asks import recipes as asks_recipes
from abstraction.inference.recipes import (AnswerInput, PictureInput, SpeakInput, StepError, TranscribeInput, answer, picture,
                                          speak, transcribe)
from abstraction.job.acceptance import RequestIdentity

cases_file, endpoint = sys.argv[1:]
library = Library()


def text(case):
    return "a" * case["text_bytes"] if case.get("text_bytes") else case.get("text", "")


def run(case):
    cancellation = None
    if case.get("cancel_after_ms"):
        cancellation = library.cancellation()
        threading.Timer(case["cancel_after_ms"] / 1000, cancellation.signal).start()
    transport = FrameTransport(library, endpoint, timeout=20.0, cancellation=cancellation)
    observed = {}
    try:
        if case["call"] == "Answer":
            out = answer(transport, AnswerInput(request=api.RequestV4(
                identity=RequestIdentity(key="case-" + case["model"].replace("/", "-"), history_epoch="stand-in"),
                target=api.ChatTarget(model=case["model"]),
                content=api.ChatContentV4(guarantees=[], messages=[api.ChatMessage(
                    role=api.Role.USER, parts=[api.ChatInputPart(kind=api.PartKind.TEXT, text=text(case))])]))))
            observed["answer"] = "".join(p.text for p in out.parts)
            observed["parts"] = len(out.parts)
            if out.result is not None:
                observed["outcome"] = str(out.result.outcome.value)
        elif case["call"] == "Picture":
            out = picture(transport, PictureInput(request=api.ImageRequestV2(
                target=api.Target(model=case["model"]),
                content=api.ImageRequestContent(mode=api.ImageMode.GENERATE, prompt=text(case), size="auto", count=1, guarantees=[]))))
            observed["images"] = len(out.images)
            if out.reply is not None:
                observed["outcome"] = str(out.reply.outcome.value)
        elif case["call"] == "Speak":
            out = speak(transport, SpeakInput(request=api.SpeechRequest(
                model=case["model"], voice="stand-in", text=text(case), format=api.SpeechFormat.WAV, guarantees=[])))
            observed["audio"] = b"".join(bytes(c.data) for c in out.chunks).decode("utf-8")
            observed["chunks"] = len(out.chunks)
            if out.reply is not None:
                observed["outcome"] = str(out.reply.outcome.value)
        elif case["call"] == "Transcribe":
            out = transcribe(transport, TranscribeInput(request=api.TranscriptionRequest(
                model=case["model"], audio_digest="sha256:" + "0" * 64, media_type="audio/wav",
                timestamps=api.TimestampMode.SEGMENT, guarantees=[])))
            observed["transcript"] = "".join(s.text for s in out.segments)
            observed["segments"] = len(out.segments)
            if out.reply is not None:
                observed["outcome"] = str(out.reply.outcome.value)
        elif case["call"] == "Embed":
            out = api.EmbedderClient(transport).embed(api.EmbedRequest(model=case["model"], inputs=case["inputs"], guarantees=[]))
            observed.update(vectors=len(out.vectors), dimensions=out.dimensions, outcome=str(out.outcome.value))
        elif case["call"] == "AwaitPermission":
            # The model names the question; "-" names none.
            question = "" if case["model"] == "-" else case["model"]
            out = asks_recipes.await_permission(transport, asks_recipes.AwaitPermissionInput(question=question))
            observed["state"] = str(getattr(out.state, "value", out.state))
        else:
            raise ValueError("the case names call " + case["call"])
    except Exception as error:  # every failure is an observation the runner judges
        observed["failed"] = True
        observed["cause"] = str(error)
        cause = error
        if isinstance(error, (StepError, asks_recipes.StepError)):
            if error.cause:
                observed["cause"] = error.cause
            cause = error.error
        if isinstance(cause, FrameError) and cause.status == CANCELLED:
            observed["cancelled"] = True
        if isinstance(cause, FrameError) and cause.status == IPC_TOO_LARGE:
            observed["too_large"] = True
    finally:
        if cancellation is not None:
            cancellation.close()
    return observed


with open(cases_file, encoding="utf-8") as f:
    cases = json.load(f)["cases"]
for case in cases:
    sys.stdout.write("CASE\t%s\t%s\n" % (case["name"], json.dumps(run(case), sort_keys=True)))
    sys.stdout.flush()
