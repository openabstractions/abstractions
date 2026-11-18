"""A Python application adopts logging in one line and writes or crashes.

    program.py write <endpoint>   start("adopt-python"), log one INFO record
                                  "first record from python" with
                                  language=python, close, exit 0 once the
                                  record was written
    program.py crash <endpoint>   start("adopt-python"), then force_crash()
                                  raises RuntimeError("forced crash from python")

The endpoint is the runtime's resolver endpoint, used explicitly and
unverified, so the program never reaches an installed runtime. build.py names
the environment: PYTHONPATH with the identity, facade and logging sources, and
ABSTRACTION_IPC_LIBRARY naming the shared abstraction_ipc library.
"""
import logging
import sys


def force_crash():
    raise RuntimeError("forced crash from python")


def main(argv):
    if len(argv) != 2 or argv[0] not in ("write", "crash") or not argv[1]:
        print(__doc__)
        return 0 if argv == ["--help"] else 2
    mode, endpoint = argv
    from abstraction.facade.client import Machine
    from abstraction.logging.adopt import start

    handler = start("adopt-python", machine=Machine(endpoint, timeout=10.0))
    if mode == "crash":
        force_crash()
    logging.getLogger("adopt-python").info("first record from python", extra={"language": "python"})
    counts = handler.close()
    if counts.written < 1 or counts.dropped or counts.failed:
        print("adopt-python: record not written: %r" % (counts,), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
