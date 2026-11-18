import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from examples.engine_control_demo import compare_capture
import os
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))  # personfolders.py beside this file
from personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)


class EngineControlDemoTests(unittest.TestCase):
    def setUp(self):
        state = {"resource": "card:0", "instrument": "windows-gpu-counters"}
        old = {"lease": "lease-1", "evidence": "verified", "amount": 4096}
        new = {"lease": "lease-2", "evidence": "verified", "amount": 8192}
        claim = {"lease": "lease-1", "evidence": "claimed", "amount": 9999}
        self.before = dict(state, observed="2026-12-03T11:30:01Z", holders=[old, claim])
        self.after = dict(state, observed="2026-12-03T11:30:03Z", holders=[new, claim])
        self.freed = {
            "time": "2026-12-03T11:30:02Z",
            "attrs": {
                "oa_event": "resource.freed",
                "resource": "card:0",
                "lease.private": "lease-1",
                "asker_lease.private": "lease-2",
                "holder.private": "lemonaded.exe",
                "asker.private": "python.exe",
                "amount.private": "4096"
            },
        }

    def test_compare_saved_records_with_distinct_leases(self):
        with tempfile.TemporaryDirectory() as folder:
            files = [Path(folder) / name for name in ("before.json", "freed.json", "after.json")]
            for path, record in zip(files, (self.before, self.freed, self.after), strict=True):
                path.write_text(json.dumps(record), encoding="utf-8")
            runner = Path(__file__).with_name("engine_control_demo.py")
            result = subprocess.run([sys.executable, "-B", str(runner), *files], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), {
            "resource": "card:0",
            "instrument": "windows-gpu-counters",
            "yielded_lease_before_bytes": 4096,
            "yielded_lease_after_bytes": 0,
            "broker_confirmed_freed_bytes": 4096,
            "granted_lease_after_bytes": 8192,
        })

    def test_refuses_a_grant_without_verified_device_use(self):
        self.after["holders"][0]["evidence"] = "claimed"
        with self.assertRaisesRegex(ValueError, "new lease using memory"):
            compare_capture(self.before, self.freed, self.after)

    def test_refuses_unrelated_or_stale_records(self):
        for field, value, message in (
            ("resource", "card:1", "same card"),
            ("observed", "2026-12-03T11:30:01Z", "bracket"),
            ("instrument", "none", "Windows GPU instrument"),
        ):
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, message):
                compare_capture(self.before, self.freed, dict(self.after, **{field: value}))

    def test_refuses_a_redacted_or_reused_lease(self):
        for value, message in (("", "name both programs and leases"), ("lease-1", "distinct programs and leases")):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, message):
                freed = dict(self.freed, attrs={**self.freed["attrs"], "asker_lease.private": value})
                compare_capture(self.before, freed, self.after)


if __name__ == "__main__":
    unittest.main()
