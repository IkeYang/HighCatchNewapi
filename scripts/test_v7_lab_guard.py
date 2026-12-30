"""Isolated lab pressure decisions use fixtures only."""
import importlib.util
import json
import tempfile
from pathlib import Path
import unittest

path = Path(__file__).resolve().parents[1] / "deploy/quality-lab/guard.py"
spec = importlib.util.spec_from_file_location("guard", path)
guard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guard)


class LabGuardTest(unittest.TestCase):
    def setUp(self):
        self.normal = dict(available=10 << 30, free=150 << 30, inodes=2_000_000,
                           usage=120 << 20, load=1, cpus=8, wait=.01, cpu=.25, health_failures=0)

    def test_aborts_instead_of_retrying_under_critical_pressure(self):
        for change in [dict(available=3 << 30), dict(free=60 << 30), dict(inodes=100),
                       dict(usage=900 << 20)]:
            self.assertEqual(guard.decision({**self.normal, **change}, {"busy": 4}), (True, True))

    def test_sustained_pressure_degrades_then_recovers(self):
        for change in [dict(cpu=.93), dict(load=6.5), dict(wait=.5), dict(usage=740 << 20)]:
            first = {**self.normal, **change}
            self.assertEqual(guard.decision(first, {}), (False, False))
            self.assertEqual(guard.decision(first.copy(), first), (True, True))
            self.assertEqual(guard.decision(first.copy(), {"busy": 4}), (True, False))
            self.assertEqual(guard.decision(self.normal.copy(), first), (False, False))

    def test_health_failure_protects_the_main_services(self):
        bad = dict(self.normal, health_failures=2)
        self.assertEqual(guard.decision(bad, {}), (True, True))
        self.assertEqual(guard.decision(self.normal.copy(), bad), (False, False))

    def test_rotation_limits_private_measurements_without_recording_source_text(self):
        with tempfile.TemporaryDirectory() as tmp:
            log = Path(tmp, 'resources.jsonl')
            for t in range(12):
                guard.measure(log, dict(self.normal, at=t, unexpected="never emit"), limit=120)
            parts = list(Path(tmp).glob('resources.jsonl*'))
            self.assertEqual(4, len(parts))
            for path in parts:
                self.assertEqual(path.stat().st_mode & 0o077, 0)
                self.assertNotIn("never emit", path.read_text())
            self.assertEqual(11, json.loads(log.read_text().splitlines()[-1])["at"])
            self.assertEqual(8, json.loads(log.with_suffix('.jsonl.3').read_text().splitlines()[-1])["at"])

    def test_usage_samples_keep_swap_counters_and_omit_unknown_fields(self):
        with tempfile.TemporaryDirectory() as tmp:
            log = Path(tmp, "resources.jsonl")
            guard.measure(log, dict(self.normal, swap=4096, pswpin=2, pswpout=3, other=99))
            row = json.loads(log.read_bytes())
            self.assertEqual((row.get("swap"), row.get("pswpin"), row.get("pswpout")), (4096, 2, 3))
            self.assertNotIn("other", row)

    def test_log_error_cannot_block_safety_decisions(self):
        with tempfile.TemporaryDirectory() as tmp:
            guard.measure(Path(tmp) / "absent" / "log", self.normal)
            self.assertEqual(guard.decision(self.normal.copy(), {}), (False, False))
