import pathlib
import tempfile
import unittest

import run_linux_coverage_shard as mod


class TestRunLinuxCoverageShard(unittest.TestCase):
    def test_filter_covered_packages_matches_makefile_exclusions(self):
        pkgs = [
            "github.com/javinizer/javinizer-go/cmd/javinizer",
            "github.com/javinizer/javinizer-go/cmd/coveragecheck",
            "github.com/javinizer/javinizer-go/cmd/javinizer-e2e",
            "github.com/javinizer/javinizer-go/internal/coverage",
            "github.com/javinizer/javinizer-go/internal/mocks",
            "github.com/javinizer/javinizer-go/internal/mocks/sub",
            "github.com/javinizer/javinizer-go/internal/tui",
            "github.com/javinizer/javinizer-go/internal/tui/components",
            "github.com/javinizer/javinizer-go/docs/swagger",
            "github.com/javinizer/javinizer-go/internal/testutil",
            "github.com/javinizer/javinizer-go/web",
            "github.com/javinizer/javinizer-go/internal/database",
            "github.com/javinizer/javinizer-go/internal/workflow",
        ]
        self.assertEqual(
            mod.filter_covered_packages(pkgs),
            [
                "github.com/javinizer/javinizer-go/cmd/javinizer",
                "github.com/javinizer/javinizer-go/internal/database",
                "github.com/javinizer/javinizer-go/internal/workflow",
            ],
        )

    def test_partition_packages_is_disjoint_exhaustive_and_balanced(self):
        pkgs = [
            "github.com/javinizer/javinizer-go/internal/database",
            "github.com/javinizer/javinizer-go/internal/workflow",
            "github.com/javinizer/javinizer-go/internal/api/batch",
            "github.com/javinizer/javinizer-go/internal/r18devdump",
            "github.com/javinizer/javinizer-go/internal/alpha",
            "github.com/javinizer/javinizer-go/internal/beta",
            "github.com/javinizer/javinizer-go/internal/gamma",
            "github.com/javinizer/javinizer-go/internal/delta",
        ]
        buckets = mod.partition_packages(pkgs, 2)
        self.assertEqual(len(buckets), 2)
        self.assertIn("github.com/javinizer/javinizer-go/internal/database", buckets[0])
        self.assertIn("github.com/javinizer/javinizer-go/internal/workflow", buckets[1])
        self.assertEqual(sorted(buckets[0] + buckets[1]), sorted(pkgs))
        self.assertEqual(set(buckets[0]) & set(buckets[1]), set())

    def test_merge_profiles_sums_counts_deterministically(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            p1 = root / "s1.out"
            p2 = root / "s2.out"
            out = root / "merged.out"
            p1.write_text(
                "mode: atomic\n"
                "pkg/b.go:10.1,12.2 2 1\n"
                "pkg/a.go:1.1,5.2 3 0\n",
                encoding="utf-8",
            )
            p2.write_text(
                "mode: atomic\n"
                "pkg/a.go:1.1,5.2 3 4\n"
                "pkg/b.go:10.1,12.2 2 2\n",
                encoding="utf-8",
            )
            mod.merge_profiles([p1, p2], out)
            self.assertEqual(
                out.read_text(encoding="utf-8"),
                "mode: atomic\n"
                "pkg/a.go:1.1,5.2 3 4\n"
                "pkg/b.go:10.1,12.2 2 3\n",
            )

    def test_merge_profiles_rejects_mismatched_mode_or_stmts(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            p1 = root / "s1.out"
            p2 = root / "s2.out"
            out = root / "merged.out"
            p1.write_text("mode: atomic\npkg/a.go:1.1,5.2 3 1\n", encoding="utf-8")
            p2.write_text("mode: set\npkg/a.go:1.1,5.2 3 1\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                mod.merge_profiles([p1, p2], out)

            p2.write_text("mode: atomic\npkg/a.go:1.1,5.2 4 1\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                mod.merge_profiles([p1, p2], out)


if __name__ == "__main__":
    unittest.main()
