import unittest

import benchmark_search as bench


class BenchmarkTests(unittest.TestCase):
    def sample(self, ns):
        return "".join(f"Benchmark{case}-4 100 {ns} ns/op 1024 B/op 3 allocs/op\n"
                       for case in bench.CASES)

    def test_median_computed_per_metric(self):
        runs = [bench.parse(self.sample(n)) for n in (9000, 100, 200, 300)]
        self.assertEqual(bench.metrics(runs, "Search/Hit"), [250, 1024, 3])

    def test_reject_missing_duplicate_or_malformed_samples(self):
        sample = self.sample(100)
        for broken in ("", sample + sample, sample.split("\n", 1)[1], self.sample("nan"),
                       sample.replace("ns/op", "ms/op"), sample.replace("-4", "-1")):
            with self.subTest(sample=broken):
                with self.assertRaises(ValueError):
                    bench.parse(broken)
