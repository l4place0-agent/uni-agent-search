"""Exercise the same CLI, exit codes and profiles used by GitHub Actions."""

from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest

import coverage_gate


def profile(covered, total):
    return (
        "mode: atomic\n"
        f"module/a.go:1.1,2.2 {covered} 15\n"
        f"module/b.go:3.1,4.2 {total - covered} 0\n"
        "module/c.go:5.1,5.1 0 1\n"
    )


class CoverageTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.current = Path(temp.name) / "current.out"
        self.base = self.current.with_name("base.out")

    def check(self, code, current, base=None):
        self.current.write_text(current, encoding="utf-8")
        cmd = [sys.executable, coverage_gate.__file__, self.current]
        if base is not None:
            self.base.write_text(base, encoding="utf-8")
            cmd.extend(["--base", self.base])
        result = subprocess.run(cmd, capture_output=True, text=True)
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        return result.stdout

    def test_weights_statements_not_visits_or_blocks(self):
        output = self.check(0, profile(1611, 2074))
        self.assertIn("Candidate | 1611/2074", output)
        self.check(1, profile(1610, 2074))

    def test_same_percentage_with_more_statements_and_improvement(self):
        self.check(0, profile(16, 20), profile(4, 5))
        self.check(0, profile(17, 20), profile(4, 5))

    def test_decrease_that_rounds_to_the_same_percentage(self):
        self.check(1, profile(8000, 10000), profile(8001, 10000))

    def test_lower_base_cannot_reduce_the_floor(self):
        self.check(1, profile(75, 100), profile(70, 100))

    def test_unusable_input_is_never_a_pass(self):
        good = profile(9, 10)
        for broken in ("", "mode: atomic\n", profile(0, 0), good + "invalid\n",
                       good.replace("atomic", "set"), good.replace(" 15", " -1"),
                       good + "module/a.go:1.1,2.2 9 3\n"):
            with self.subTest(broken=broken):
                self.check(2, broken, good)
                self.check(2, good, broken)

    def test_missing_base_cannot_silently_use_floor(self):
        self.current.write_text(profile(9, 10), encoding="utf-8")
        result = subprocess.run([sys.executable, coverage_gate.__file__, self.current,
                                 "--base", self.base], capture_output=True)
        self.assertEqual(result.returncode, 2)


if __name__ == "__main__":
    unittest.main()
