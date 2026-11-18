import unittest

from conformance.clients.ipc_budget.run import TIMEOUT, TIMEOUT_COMPLETION_MARGIN_MS, verify_timeout


class TimeoutPrecisionTests(unittest.TestCase):
    def test_completion_must_be_near_the_configured_deadline(self):
        due = 8000
        for elapsed in (due - 1, due, due + TIMEOUT_COMPLETION_MARGIN_MS):
            with self.subTest(elapsed=elapsed):
                verify_timeout(f"error {TIMEOUT} {elapsed}", due)
        for elapsed in (due - 2, due + TIMEOUT_COMPLETION_MARGIN_MS + 1, 14000):
            with self.subTest(elapsed=elapsed), self.assertRaises(RuntimeError):
                verify_timeout(f"error {TIMEOUT} {elapsed}", due)
