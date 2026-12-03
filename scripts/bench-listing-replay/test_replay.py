#!/usr/bin/env python3
"""Tests of bench-listing-replay's store generator, call mix and guards.

Run them with:  python3 -m unittest discover -s scripts/bench-listing-replay

They start no bd and no Dolt: they check the parts every result rests on,
which are the generated rows, the mix and the refusal to touch a live store.
"""

import json
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import replay  # noqa: E402


class StoreShape(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.today = replay.generate(1)
        cls.grown = replay.generate(3)

    def test_measured_counts_are_exact(self):
        s = replay.shape(self.today)
        m = replay.MEASURED
        self.assertEqual(s["wisps"], m["wisps"])
        self.assertEqual(s["wisp_labels"], m["wisp_labels"])
        self.assertEqual(s["tickets"], m["tickets"])
        self.assertEqual(s["closed_order_tracking"],
                         m["closed_tracking_previous_day"] + m["closed_tracking_sample_day"])
        self.assertEqual(s["issues"], replay.ASSUMED["issues"])

    def test_every_bead_has_a_status_the_mix_asks_for(self):
        s = replay.shape(self.today)
        for table in ("issues", "wisps"):
            self.assertEqual(
                s[table], s[table + "_open"] + s[table + "_in_progress"] + s[table + "_closed"])

    def test_growth_multiplies_closed_beads_only(self):
        one, three = replay.shape(self.today), replay.shape(self.grown)
        for table in ("issues", "wisps"):
            self.assertEqual(three[table + "_closed"], 3 * one[table + "_closed"])
            self.assertEqual(three[table + "_open"], one[table + "_open"])
            self.assertEqual(three[table + "_in_progress"], one[table + "_in_progress"])
        self.assertEqual(three["closed_order_tracking"], 3 * one["closed_order_tracking"])

    def test_first_block_is_the_same_at_every_scale(self):
        self.assertEqual(self.today[0].rows, self.grown[0].rows)
        self.assertEqual(self.today[0].tickets, self.grown[0].tickets)
        self.assertEqual(self.today[0].roots, self.grown[0].roots)
        self.assertEqual(self.today[0].show_ids, self.grown[0].show_ids)

    def test_generation_is_repeatable(self):
        again = replay.generate(1)
        self.assertEqual(self.today[0].rows, again[0].rows)

    def test_ids_are_unique_and_rows_refer_to_rows_that_exist(self):
        issues = [r["id"] for b in self.grown for r in b.rows["issues"]]
        wisps = [r["id"] for b in self.grown for r in b.rows["wisps"]]
        self.assertEqual(len(issues), len(set(issues)))
        self.assertEqual(len(wisps), len(set(wisps)))
        issue_ids, wisp_ids = set(issues), set(wisps)
        self.assertFalse(issue_ids & wisp_ids)
        for block in self.grown:
            for table, owners in (("labels", issue_ids), ("wisp_labels", wisp_ids),
                                  ("comments", issue_ids), ("wisp_comments", wisp_ids)):
                for row in block.rows[table]:
                    self.assertIn(row["issue_id"], owners)
            for table, owners in (("dependencies", issue_ids), ("wisp_dependencies", wisp_ids)):
                for row in block.rows[table]:
                    self.assertIn(row["issue_id"], owners)
                    targets = [row["depends_on_issue_id"], row["depends_on_wisp_id"],
                               row["depends_on_external"]]
                    self.assertEqual(sum(t is not None for t in targets), 1)
                    if row["depends_on_issue_id"]:
                        self.assertIn(row["depends_on_issue_id"], issue_ids)
                    if row["depends_on_wisp_id"]:
                        self.assertIn(row["depends_on_wisp_id"], wisp_ids)

    def test_label_and_dependency_keys_are_unique(self):
        for block in self.grown:
            for table in ("labels", "wisp_labels"):
                keys = [(r["issue_id"], r["label"]) for r in block.rows[table]]
                self.assertEqual(len(keys), len(set(keys)))
            for table in ("dependencies", "wisp_dependencies"):
                keys = [(r["issue_id"], r["depends_on_issue_id"], r["depends_on_wisp_id"])
                        for r in block.rows[table]]
                self.assertEqual(len(keys), len(set(keys)))

    def test_history_blocks_add_nothing_under_the_first_blocks_beads(self):
        first = {r["id"] for r in self.today[0].rows["issues"]}
        for block in self.grown[1:]:
            for table in ("dependencies", "wisp_dependencies"):
                for row in block.rows[table]:
                    self.assertNotIn(row["depends_on_issue_id"], first)
            for row in block.rows["issues"] + block.rows["wisps"]:
                self.assertEqual(row["status"], "closed")
                self.assertNotIn(row["metadata"].get("gc.root_bead_id"), first)

    def test_closed_beads_have_a_closing_time_and_others_do_not(self):
        for block in self.grown:
            for row in block.rows["issues"] + block.rows["wisps"]:
                self.assertEqual(row["closed_at"] is not None, row["status"] == "closed")


class Sql(unittest.TestCase):
    def test_values_are_quoted(self):
        self.assertEqual(replay.sql_value(None), "NULL")
        self.assertEqual(replay.sql_value(7), "7")
        self.assertEqual(replay.sql_value("it's"), "'it''s'")
        self.assertEqual(replay.sql_value("a\\b\nc"), "'a\\\\b\\nc'")
        self.assertEqual(replay.sql_value({"b": 1, "a": "x"}), "'{\"a\":\"x\",\"b\":1}'")

    def test_files_hold_every_row(self):
        blocks = replay.generate(1)
        with tempfile.TemporaryDirectory() as tmp:
            paths = replay.write_sql(blocks, tmp, rows_per_statement=1000)
            rows = 0
            for path in paths:
                with open(path, encoding="utf-8") as f:
                    text = f.read()
                self.assertTrue(text.startswith("SET FOREIGN_KEY_CHECKS=0;\n"))
                rows += text.count("\n(")
            self.assertEqual(rows, sum(len(v) for v in blocks[0].rows.values()))


class Mix(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.today = replay.generate(1)[0]

    def test_callers_match_the_measured_counts(self):
        callers = {}
        for _, caller, per_block, _, _ in replay.MIX:
            callers[caller] = callers.get(caller, 0) + per_block
        self.assertEqual(callers, replay.MEASURED_CALLERS)

    def test_schedule_holds_every_call_in_time_order(self):
        calls = replay.schedule(self.today, 2)
        self.assertEqual(len(calls), 2 * sum(replay.MEASURED_CALLERS.values()))
        times = [c.at for c in calls]
        self.assertEqual(times, sorted(times))
        self.assertLess(times[-1], 2 * replay.BLOCK_SECONDS)
        self.assertFalse(any("{id}" in a for c in calls for a in c.argv))

    def test_every_block_has_the_same_number_of_calls(self):
        calls = replay.schedule(self.today, 3)
        per_block = [0, 0, 0]
        for call in calls:
            per_block[int(call.at // replay.BLOCK_SECONDS)] += 1
        self.assertEqual(per_block, [sum(replay.MEASURED_CALLERS.values())] * 3)

    def test_distinct_commands_cover_every_id_once(self):
        calls = replay.distinct_calls(self.today)
        self.assertEqual(len(calls), len({c.argv for c in calls}))
        tracker = [c for c in calls if c.klass == "tracker.children"]
        self.assertEqual(len(tracker), replay.MEASURED["tickets"])
        # The supervisor and the short commands issue the same molecule lookups.
        for kind in ("root.list", "root.query", "parent.list", "parent.query"):
            lookups = [c for c in calls if c.klass == "molecule." + kind]
            self.assertEqual(len(lookups), replay.ASSUMED["workflow_roots"])

    def test_the_mix_only_reads(self):
        for _, _, _, _, argv in replay.MIX:
            verb = [a for a in argv if not a.startswith("-") and a != "tracker-sync"][0]
            self.assertIn(verb, ("list", "query", "ready", "show"))


class Report(unittest.TestCase):
    @staticmethod
    def row(binary, store="s1", sha="aa", dolt_cpu=1.0, argv=("list",)):
        return {"class": "dispatcher.ready", "argv": list(argv), "sample": 0, "round": 0,
                "store": store, "binary": binary, "exit": 0, "wall": 2.0, "bd_cpu": 0.5,
                "dolt_cpu": dolt_cpu, "bytes": 10, "sha256": sha, "rows": 3}

    def test_an_hour_holds_twelve_blocks_of_the_mix(self):
        hourly = replay.calls_per_hour()
        self.assertEqual(sum(hourly.values()), 12 * sum(replay.MEASURED_CALLERS.values()))
        self.assertEqual(hourly["tracker.children"], 12 * 390)
        self.assertEqual(hourly["molecule.root.list"], 12 * (108 + 45))

    def test_cost_per_call_is_the_median_and_adds_bd_and_dolt(self):
        rows = [self.row("baseline", dolt_cpu=c) for c in (1.0, 3.0, 2.0)]
        cell = replay.timing_table(rows)["dispatcher.ready"][("s1", "baseline")]
        self.assertEqual((cell["dolt_cpu"], cell["cpu"], cell["n"], cell["rows"]), (2.0, 2.5, 3, 3))

    def test_a_failed_call_is_left_out_of_the_costs(self):
        failed = self.row("baseline", dolt_cpu=99.0)
        failed["exit"] = 1
        cell = replay.timing_table([self.row("baseline"), failed])["dispatcher.ready"]
        self.assertEqual(cell[("s1", "baseline")]["dolt_cpu"], 1.0)

    def test_outputs_that_differ_only_in_dependency_order_hold_the_same_beads(self):
        blocks = {"depends_on_id": "a", "type": "blocks"}
        parent = {"depends_on_id": "b", "type": "parent-child"}
        one = json.dumps([{"id": "x", "dependencies": [blocks, parent]}, {"id": "y"}]).encode()
        other = json.dumps([{"id": "x", "dependencies": [parent, blocks]}, {"id": "y"}]).encode()
        self.assertNotEqual(one, other)
        self.assertEqual(replay.sorted_dependencies(one), replay.sorted_dependencies(other))

    def test_any_other_difference_is_still_a_difference(self):
        blocks = {"depends_on_id": "a", "type": "blocks"}
        base = json.dumps([{"id": "x", "dependencies": [blocks]}, {"id": "y"}]).encode()
        for changed in (
                [{"id": "y"}, {"id": "x", "dependencies": [blocks]}],          # row order
                [{"id": "x", "dependencies": []}, {"id": "y"}],                # a missing edge
                [{"id": "x", "dependencies": [blocks], "labels": ["l"]}, {"id": "y"}]):
            self.assertNotEqual(replay.sorted_dependencies(base),
                                replay.sorted_dependencies(json.dumps(changed).encode()))
        self.assertIsNone(replay.sorted_dependencies(b"not json"))
        self.assertIsNone(replay.sorted_dependencies(b'{"error": "x"}'))


class Guards(unittest.TestCase):
    def test_environment_is_not_inherited(self):
        os.environ["BEADS_DIR"] = "/somewhere/live/.beads"
        os.environ["BEADS_DOLT_SERVER_PORT"] = "3307"
        try:
            env = replay.bd_env("/tmp/home", "/tmp/store/.beads", 23999)
        finally:
            del os.environ["BEADS_DIR"]
            del os.environ["BEADS_DOLT_SERVER_PORT"]
        self.assertEqual(env["BEADS_DIR"], "/tmp/store/.beads")
        self.assertEqual(env["BEADS_DOLT_SERVER_PORT"], "23999")
        self.assertEqual(env["BEADS_DOLT_SERVER_HOST"], "127.0.0.1")
        self.assertEqual(env["BD_DISABLE_METRICS"], "1")

    def test_bd_is_never_pointed_at_a_live_port(self):
        for port in replay.REFUSED_PORTS:
            with self.assertRaises(SystemExit):
                replay.bd_env("/tmp/home", "/tmp/store/.beads", port)

    def test_live_ports_are_never_picked(self):
        for port in replay.REFUSED_PORTS:
            self.assertNotEqual(replay.free_port(port), port)

    def test_a_directory_inside_a_repository_is_detected(self):
        with tempfile.TemporaryDirectory() as tmp:
            inner = os.path.join(tmp, "a", "b")
            os.makedirs(inner)
            self.assertFalse(replay.inside_git_repo(inner))
            # A worktree has a .git file, a clone a .git directory: both count.
            with open(os.path.join(tmp, ".git"), "w", encoding="utf-8") as f:
                f.write("gitdir: /elsewhere\n")
            self.assertTrue(replay.inside_git_repo(inner))

    def test_bd_cost_is_measured_per_process(self):
        result = replay.run_bd("/bin/sh", ["-c", "printf abc; printf oops >&2; exit 3"],
                               replay.base_env("/tmp"), "/", keep=True)
        self.assertEqual((result.rc, result.out, result.out_len), (3, b"abc", 3))
        self.assertEqual(result.err_tail, "oops")
        self.assertGreaterEqual(result.wall, 0)
        self.assertGreaterEqual(result.cpu, 0)

    def test_rows_of_a_listing_are_counted_at_the_top_level_only(self):
        listing = (b'[\n  {\n    "id": "a",\n    "dependencies": [\n      {\n'
                   b'        "issue_id": "a"\n      }\n    ]\n  },\n  {\n    "id": "b"\n  }\n]\n')
        self.assertEqual(replay.count_rows(listing), 2)
        self.assertEqual(replay.count_rows(b"[]\n"), 0)

    def test_help_runs(self):
        done = subprocess.run([sys.executable, replay.__file__, "--help"], capture_output=True)
        self.assertEqual(done.returncode, 0)


if __name__ == "__main__":
    unittest.main()
