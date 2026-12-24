"""Bounded discovery only. Run the real shard scripts, without a test binary."""
import os
import unittest

import coverage_review as review
import verify
from test_coverage_review import shard_cases
from check_shard_coverage import listed_tests


class Selection(unittest.TestCase):
    def test_real_lists(self):
        # Independently discover every shard from the source without fixture
        # additions. Exercise the actual shell selectors at both boundaries
        # by default. A full sweep spawns tens of thousands of processes.
        manifests = shard_cases(synthetic=False)
        for label, script, offset, count, total in (
            ("//cmd/bd:bd_embedded_test", "embedded", 0, 50, 100),
            ("//cmd/bd:bd_embedded_part2_test", "embedded", 50, 50, 100),
            ("//internal/storage/embeddeddolt:embeddeddolt_embedded_test", "embedded-storage", 0, 40, 40),
            ("//cmd/bd:bd_proxied_test", "proxied", 0, 34, 34),
            ("//internal/storage/dolt:dolt_server_full_test", "server-storage", 0, 16, 16),
        ):
            path = f".github/scripts/{script}-test-shard.sh"
            indices = range(count) if os.getenv("NATIVE_FULL_LISTS") == "1" else (0, count - 1)
            for i in indices:
                print(path, i + offset + 1, total, flush=True)
                actual = sorted(listed_tests(path, i + offset + 1, total))
                self.assertEqual(actual, manifests[label][i])
        self.assertEqual(manifests[verify.MANAGED], [sorted(verify.managed_names(i)) for i in range(1, 4)])
        self.assertEqual(manifests.keys(), review.MANIFESTS.keys())
        for label, shards in manifests.items():
            digest = review.sha(review.canonical(shards))
            print(label, len(shards), sum(map(len, shards)), digest)
            self.assertTrue(all(shards))
            self.assertEqual(digest, review.MANIFESTS[label], label)


if __name__ == "__main__":
    unittest.main(verbosity=2)
