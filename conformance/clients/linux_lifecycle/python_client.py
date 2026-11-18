"""Installed Python job client for the Linux lifecycle fixture.

Run with python3 -I python_client.py PACKAGES MODE ...; PACKAGES holds the
installed identity, facade, job and download-request packages, and
ABSTRACTION_IPC_PREFIX names the installed shared IPC library. It uses default
bootstrap and installation-selected trust and prints the same tokens as the C++
application: IDENTITY, ACCEPTED, UNKNOWN, RECONCILED, NOT_ACCEPTED, RESULT, ERROR.

  submit URL SIZE DIGEST KEY
  result KEY EPOCH OPERATION SECONDS
"""
import io
import sys
import time

sys.path.insert(0, sys.argv[1])
from abstraction.ipc import FrameError  # noqa: E402
from abstraction.facade.client import Machine, ResolutionError  # noqa: E402
from abstraction.facade import Scope
import abstraction.job.acceptance as job  # noqa: E402
import abstraction.job.recipes as recipes  # noqa: E402
import abstraction.download.request as download  # noqa: E402

RECONCILIATION = ["abstraction.job/reconciliation@1"]


def bind(seconds):
    """The resolved job service's binding, under installation-selected trust."""
    return Machine(deadline=time.monotonic() + seconds).resolve_service(
        "abstraction.job/operations@1", guarantees=RECONCILIATION, scope=Scope.LOCAL)


def report(label, result):
    if result.outcome == "accepted" and result.receipt is not None:
        r = result.receipt
        print(label, r.operation_id, r.logical_owner, r.identity.history_epoch, r.identity.key, flush=True)
    else:
        print("NOT_ACCEPTED", result.outcome, result.reason, flush=True)


def main():
    mode, args = sys.argv[2], sys.argv[3:]
    if mode == "submit" and len(args) == 4:
        url, size, digest, key = args
        jobs = bind(15)
        window = job.RecoverableAcceptanceClient(jobs).get_history_window()
        identity = job.RequestIdentity(key=key, history_epoch=window.history_epoch)
        artifact = download.Artifact(digest="" if digest == "-" else digest, size=int(size))
        request = download.Request(artifact=artifact, sources=[download.Source(scheme="http", locator=url)])
        submission = job.Submission(identity=identity, kind="download", spec=download.encode(request),
                                    required_guarantees=RECONCILIATION)
        print("IDENTITY", identity.key, identity.history_epoch, flush=True)
        try:
            report("ACCEPTED", job.RecoverableAcceptanceClient(jobs).submit(submission))
        except FrameError as error:
            print("UNKNOWN frame", error.status, flush=True)
            report("RECONCILED", job.RecoverableAcceptanceClient(bind(15)).reconcile(identity))
        return 0
    if mode == "result" and len(args) == 4:
        key, epoch, operation, seconds = args
        deadline = time.monotonic() + int(seconds)
        jobs = bind(int(seconds))
        identity = job.RequestIdentity(key=key, history_epoch=epoch)
        recovered = job.RecoverableAcceptanceClient(jobs).reconcile(identity)
        report("RECONCILED", recovered)
        if recovered.outcome != "accepted" or recovered.receipt.operation_id != operation:
            return 4
        while True:
            observed = job.OperationControlClient(jobs).observe_work(identity)
            if observed.outcome != "observed":
                raise RuntimeError("operation unobservable: " + observed.outcome)
            if observed.snapshot.receipt.operation_id != operation:
                raise RuntimeError("operation changed")
            if observed.snapshot.state == "complete":
                break
            if observed.snapshot.state in ("failed", "cancelled"):
                print("FAILED", observed.snapshot.state, flush=True)
                return 5
            if time.monotonic() >= deadline:
                raise RuntimeError("observation budget expired")
            time.sleep(0.1)
        output = io.BytesIO()
        copied = recipes.copy_result(jobs, recipes.CopyResultInput(
            identity=identity, owner=recovered.receipt.logical_owner, destination=output, parallel=16)).written
        body = output.getvalue()
        if copied != len(body):
            raise RuntimeError("copy count differs")
        print("RESULT", len(body), body.hex(), flush=True)
        return 0
    print("unknown mode", file=sys.stderr)
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main())
    except ResolutionError as error:
        # Resolution failures, including an absent runtime, carry the transport cause.
        print("ERROR resolution", error.status, error, flush=True)
        sys.exit(6)
    except FrameError as error:
        print("ERROR frame", error.status, error, flush=True)
        sys.exit(6)
    except Exception as error:
        print("ERROR", type(error).__name__, error, flush=True)
        sys.exit(7)
