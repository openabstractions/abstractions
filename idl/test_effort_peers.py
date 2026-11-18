"""Old and new peers across the max and on reasoning words.

An older router peer's codec is the generated codec without the two new
members of abstraction.router ReasoningEffort: the generator emits exactly
that for the earlier definition. An older inference peer's codec is the
published one, read from git at the last published release.
"""

import pathlib
import subprocess
import sys
import types
import unittest
import os
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)

ROOT = pathlib.Path(__file__).resolve().parents[1]
FLAT = ROOT / "openabstractions-flat"
ROUTER = FLAT / "abstraction-router/py/abstraction/router/_codec.py"
INFERENCE = FLAT / "abstraction-inference/py/abstraction/inference/api/_codec.py"
PUBLISHED = "5cc3d31e30fb"
DEPENDENCIES = [FLAT / "abstraction-rights/py", FLAT / "abstraction-job/py"]


def codec(path, name, older):
    for folder in DEPENDENCIES:
        if str(folder) not in sys.path:
            sys.path.append(str(folder))
    if older == "published":
        relative = path.relative_to(ROOT).as_posix()
        source = subprocess.run(["git", "-C", str(ROOT), "show", f"{PUBLISHED}:{relative}"],
                                check=True, capture_output=True, text=True, encoding="utf-8").stdout
    else:
        source = path.read_text(encoding="utf-8")
    if older is True:
        for member in ('    MAX = "max"\n', '    ON = "on"\n'):
            if member not in source:
                raise AssertionError(f"{path.name} lacks {member.strip()}")
            source = source.replace(member, "")
    module = types.ModuleType(name)
    module.__file__ = str(path)
    sys.modules[name] = module
    exec(compile(source, str(path), "exec"), module.__dict__)
    return module


class EffortPeers(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.new_router = codec(ROUTER, "new_router", False)
        cls.old_router = codec(ROUTER, "old_router", True)
        cls.new_inference = codec(INFERENCE, "new_inference", False)
        cls.old_inference = codec(INFERENCE, "old_inference", "published")

    def test_old_client_reads_a_new_runtimes_levels(self):
        new, old = self.new_router, self.old_router
        listing = new.ReasoningSupport(efforts=[new.ReasoningEffort.NONE, new.ReasoningEffort.LOW, new.ReasoningEffort.HIGH, new.ReasoningEffort.MAX],
                                       default_effort=new.ReasoningEffort.HIGH)
        read = old.from_json(old.ReasoningSupport, new.to_json(listing))
        self.assertEqual([str(e) for e in read.efforts], ["none", "low", "high", "max"])
        switch = new.ReasoningSupport(efforts=[new.ReasoningEffort.NONE, new.ReasoningEffort.ON], default_effort=new.ReasoningEffort.ON)
        read = old.from_json(old.ReasoningSupport, new.to_json(switch))
        self.assertEqual([str(e) for e in read.efforts], ["none", "on"])
        self.assertEqual(str(read.default_effort), "on")

    def test_old_client_reads_a_new_runtimes_answer_at_every_level(self):
        new, old = self.new_inference, self.old_inference
        # A new runtime writes effort only for the four published words and
        # level for every word; an old client reads each answer.
        for word in ("none", "low", "medium", "high", "max", "on"):
            applied = new.ChatReasoningApplied(level=new.ChatReasoningLevel(word), support=new.ChatReasoningSupport.APPLIED)
            if word in ("none", "low", "medium", "high"):
                applied.effort = new.ChatReasoningEffort(word)
            result = new.ChatResult(outcome=new.ChatResultOutcome.COMPLETED, finish_reason=new.FinishReason.STOP, reasoning_applied=applied)
            read = old.from_json(old.ChatResult, new.to_json(result))
            self.assertEqual(str(read.outcome), "completed")
            effort = read.reasoning_applied.effort
            self.assertEqual(None if effort is None else str(effort), applied.effort and str(applied.effort))

    def test_new_client_works_with_an_old_runtime(self):
        new, old = self.new_router, self.old_router
        listing = old.ReasoningSupport(efforts=[old.ReasoningEffort.NONE, old.ReasoningEffort.LOW, old.ReasoningEffort.HIGH], default_effort=old.ReasoningEffort.HIGH)
        read = new.from_json(new.ReasoningSupport, old.to_json(listing))
        self.assertEqual([str(e) for e in read.efforts], ["none", "low", "high"])
        # A new client picks from those levels; the old runtime reads them.
        ni, oi = self.new_inference, self.old_inference
        for word in read.efforts:
            ask = ni.ChatReasoning(effort=ni.ChatReasoningEffort(str(word)))
            self.assertEqual(str(oi.from_json(oi.ChatReasoning, ni.to_json(ask)).effort), str(word))
        answer = oi.ChatResult(outcome=oi.ChatResultOutcome.COMPLETED, finish_reason=oi.FinishReason.LENGTH,
                               reasoning_applied=oi.ChatReasoningApplied(effort=oi.ChatReasoningEffort.MEDIUM, support=oi.ChatReasoningSupport.APPLIED))
        self.assertEqual(str(ni.from_json(ni.ChatResult, oi.to_json(answer)).reasoning_applied.effort), "medium")


if __name__ == "__main__":
    unittest.main()
