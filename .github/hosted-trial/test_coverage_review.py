"""Synthetic collector and artifact fixtures. No Actions, builds or credentials."""
import ast
import copy
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

import coverage_review as review
from coverage_review import canonical, sha


def go_builds():
    labels = []
    for name in subprocess.check_output(["git", "ls-files", "*BUILD.bazel"], text=True).splitlines():
        path = Path(name)
        for node in ast.parse(path.read_text()).body:
            if not isinstance(node, ast.Expr) or not isinstance(node.value, ast.Call):
                continue
            if ast.unparse(node.value.func) in ("go_library", "go_binary"):
                label, = [ast.literal_eval(a.value) for a in node.value.keywords if a.arg == "name"]
                package = "" if path.parent == Path(".") else path.parent.as_posix()
                labels.append(f"//{package}:{label}")
    return sorted(labels)


def checksum(name):
    # POSIX cksum on short ASCII names for unpinned tests. Avoid thousands
    # of child processes when exercising server-storage offline.
    data = name.encode("ascii")
    value = 0
    for byte in data + bytes([len(data)]):
        value ^= byte << 24
        for _ in range(8):
            value = ((value << 1) ^ (0x04C11DB7 if value >> 31 else 0)) & 0xFFFFFFFF
    return value ^ 0xFFFFFFFF


def shard_cases(*, synthetic=True):
    cases = {}
    for script, total, labels, package, prefix in (
        ("embedded-cmd", 100, ["//cmd/bd:bd_embedded_test", "//cmd/bd:bd_embedded_part2_test"],
         "cmd/bd", "TestEmbedded"),
        ("embedded-storage", 40, ["//internal/storage/embeddeddolt:embeddeddolt_embedded_test"],
         "internal/storage/embeddeddolt", "Test"),
        ("proxied-cmd", 34, ["//cmd/bd:bd_proxied_test"], "cmd/bd", "Test(?:ProxiedServer|ServerMode)"),
        ("server-storage", 16, ["//internal/storage/dolt:dolt_server_full_test"], "internal/storage/dolt", "Test"),
    ):
        pins = {}
        for line in Path(f".github/scripts/{script}-test-shards.txt").read_text().splitlines():
            fields = line.partition("#")[0].split()
            if fields and int(fields[0]) == total:
                pins[fields[2]] = int(fields[1]) - 1
        names = {n for p in Path(package).glob("*_test.go")
                 for n in re.findall("^func (" + prefix + r"[A-Za-z0-9_]*)", p.read_text(), re.M)}
        # The runner component can also be tested before the storage port
        # is overlaid. Its synthetic input includes the nine added cases.
        if synthetic and script == "server-storage":
            names.update(("TestOpenServerConnectionCreationFacts", "TestRootMetadataDirectRead"))
        if synthetic and script == "embedded-storage":
            names.update("TestEmbeddedRootMetadata" + suffix for suffix in (
                "ForkUpgrade", "RebuiltWispShapes", "IndexUpgradeAndUpdates", "NumberedOnlyControl",
                "ConsentAtCurrentCursors", "IndexConflictResolution", "WrongField"))
        for label in labels:
            cases[label] = [[] for _ in range(min(total, 50))]
        for name in sorted(names - {"TestMain", "TestConformance"}):
            n = pins.get(name, checksum(name) % total)
            cases[labels[n // 50]][n % 50].append(name)
    managed = [[], [], []]
    for line in Path("cmd/bd/managed_local_shards.txt").read_text().splitlines():
        if fields := line.partition("#")[0].split():
            managed[int(fields[0]) - 1].append(fields[1])
    cases["//cmd/bd:bd_managed_local_test"] = list(map(sorted, managed))
    return cases


def fixture():
    base, head, merge, tree = (c * 40 for c in "abcd")
    subject = dict(action="synchronize", sender_type="User", author_type="User",
                   repo=review.REPO, repo_id=review.REPO_ID, head_repo_id=review.REPO_ID,
                   base_repo_id=review.REPO_ID, private=False, event="pull_request", pr=15,
                   draft=False, ref="refs/pull/15/merge", target="release/her-710-4c21dde",
                   opt_in=f"15:{base}:{head}", parents=[base, head], base=base, head=head,
                   merge=merge, tree=tree, plan=review.PLAN, sources=review.SOURCES)
    runs = {}
    for role, number, workflow, digest in (("trial", 42, "hosted-trial", review.TRIAL),
                                           ("native", 43, "pr", review.PR)):
        runs[role] = dict(id=number, attempt=1, sha=merge, sha256=digest,
                          ref=f"{review.REPO}/.github/workflows/{workflow}.yml@{subject['ref']}")
    core = dict(go=go_builds(), other=["//tools/bazel:test_env"])
    cases = shard_cases()
    pure, = re.findall(r"^ +PURE_CMD_BD_TESTS: '([^']+)'", Path(".github/workflows/bazel.yml").read_text(), re.M)
    jobs, files = {}, {}
    for i, (job, keys) in enumerate(review.inventory(core).items(), 1):
        role = "native" if job in review.WINDOWS else "trial"
        windows = role == "native" or job == review.SUPPLEMENT
        run = runs[role]
        identity = dict(name=job, job_id=i, artifact_id=i+100, artifact=f"coverage-{run['id']}-1-{job}",
                        run=run, source=subject, runner=f"fixture-{i}", image="fixture-1",
                        environment="github-hosted", os="Windows" if windows else "Linux",
                        arch="X64", label="windows-latest" if windows else "ubuntu-24.04",
                        checkout=merge, clean=True, outcome="success", conclusion="success")
        actions, expected = {}, {}
        for key in keys:
            names = []
            if key.startswith("test "):
                _, cfg, label, shard = key.split()
                names = cases[label][int(shard)-1] if label in cases else ["TestFixture", "TestFixture/sub"]
                if cfg == "ci" and shard == "1":
                    names.extend(sorted(review.CORE_CASES.get(label, set())))
                if cfg == "pure":
                    names = ["Test" + family for family in pure[6:-1].split("|")]
            elif key in review.CASE_STEPS:
                names = review.REQUIRED.get(key, ["TestExample"])
            expected[key] = dict(command_sha256=sha(key.encode()), configuration=sha(job.encode()),
                                 cases=dict.fromkeys(names, "pass"))
            actions[key] = dict(**expected[key], status="success", exit=0, attempt=1, runs=1,
                                cached=False, trace_sha256=sha(canonical([job, key])))
            if key in review.OBSERVATIONS:
                actions[key]["observation"] = review.OBSERVATIONS[key]
        data = dict(identity=identity, actions=actions)
        files[job] = canonical(data)
        jobs[job] = dict(identity=identity, artifact_sha256=sha(files[job]), expected=expected,
                         measured_sha256=sha(files[job]))
    return dict(subject=subject, runs=runs, core_builds=core, jobs=jobs), files


class Review(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.control, cls.files = fixture()

    def setUp(self):
        temp = tempfile.TemporaryDirectory(dir=".")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.control_path = self.root / "control.json"
        self.evidence = self.root / "evidence"
        self.evidence.mkdir()
        for job, data in self.files.items():
            (self.evidence / (job + ".json")).write_bytes(data)
        self.pin = self.write_control(self.control)

    def write_control(self, value):
        raw = canonical(value)
        self.control_path.write_bytes(raw)
        return sha(raw)

    def run_review(self, pin=None, current=None):
        if current is None:
            current = ":".join(["15", "a"*40, "b"*40, "c"*40, "d"*40, "42", "43"])
        return review.review(self.control_path, pin or self.pin, self.evidence, current)

    def test_stale_pair(self):
        # A previously matching set, even with its matching control digest.
        live = ["15", "a"*40, "b"*40, "c"*40, "d"*40, "42", "43"]
        for i in range(len(live)):
            changed = live.copy()
            changed[i] = "e"*40 if 1 <= i <= 4 else "44"
            with self.subTest(i=i), self.assertRaisesRegex(ValueError, "stale"):
                self.run_review(current=":".join(changed))

    def test_pinned_source(self):
        for path in review.SOURCES:
            forged = dict(review.SOURCES, **{path: "f"*64})
            with self.subTest(path=path), self.assertRaises(ValueError):
                review.validate_subject(dict(self.control["subject"], sources=forged))
        runs = copy.deepcopy(self.control["runs"])
        runs["trial"]["sha256"] = "f"*64
        with self.assertRaises(ValueError):
            review.validate_runs(runs, self.control["subject"])

    def test_supplement(self):
        for job, key in ((review.SUPPLEMENT, "drive-path"), ("doltserver", "wisp-replay"),
                         ("windows-make-shell", "cygwin")):
            self.reject(job, lambda d: d["actions"].pop(key))
            self.reject(job, lambda d: d["actions"][key].pop("observation"))
            self.reject(job, lambda d: d["actions"][key].update(status="skipped"))
            for field in review.OBSERVATIONS[key]:
                self.reject(job, lambda d: d["actions"][key]["observation"].update({field: "wrong"}))
            self.reject(job, lambda d: d["identity"]["source"].update(head="e"*40))
            self.reject(job, lambda d: d["identity"]["run"].update(id=99))
            if key == "cygwin":
                continue
            name, = review.REQUIRED[key]
            for cases in ({}, {name: "exempt"}, {name: "skipped"}, {"TestOther": "pass"},
                          {name: "pass", name + "/sub": "exempt"}):
                self.reject(job, lambda d: d["actions"][key].update(cases=cases))
                with self.subTest(key=key, cases=cases), self.assertRaises(ValueError):
                    review.check_cases(key, cases, {})


    def test_complete(self):
        jobs, actions = self.run_review()
        self.assertEqual(jobs, 23)
        self.assertEqual(sum(k.startswith("test ") for j in self.control["jobs"].values()
                             for k in j["expected"]), 734)
        self.assertEqual(len(self.control["jobs"]["release-cross"]["expected"]), 1222)
        self.assertGreater(actions, 2200)
        print(f"{jobs} synthetic jobs, {actions} actions")

    def test_trust_boundary(self):
        # A PR can manufacture a complete, internally consistent alternative
        # including matching digests. It cannot choose the protected pin.
        fake = copy.deepcopy(self.control)
        report = json.loads(self.files["proxied"])
        report["actions"]["bep"]["trace_sha256"] = "f"*64
        raw = canonical(report)
        (self.evidence / "proxied.json").write_bytes(raw)
        forged = fake["jobs"]["proxied"]
        forged["artifact_sha256"] = sha(raw)
        with self.assertRaisesRegex(ValueError, "measurement"):
            self.run_review(self.write_control(fake))
        forged["measured_sha256"] = sha(raw)
        fake_pin = self.write_control(fake)
        with self.assertRaises(ValueError):
            self.run_review()
        # Demonstrate the prerequisite. Accepting a self-supplied pin is unsafe.
        self.assertEqual(self.run_review(fake_pin)[0], 23)

    def test_revision(self):
        for k, v in (("pr", 9), ("sender_type", "Bot"), ("action", "closed"),
                     ("private", True), ("event", "push"), ("head_repo_id", 1),
                     ("base_repo_id", 1), ("ref", "refs/heads/main"), ("draft", True),
                     ("parents", ["b"*40, "a"*40]), ("plan", "c"*64)):
            with self.subTest(k=k), self.assertRaises(ValueError):
                review.validate_subject(dict(self.control["subject"], **{k: v}))
        for role in self.control["runs"]:
            for field, value in (("id", 0), ("attempt", True), ("attempt", 2), ("sha", "b"*40),
                                 ("ref", "wrong"), ("sha256", "")):
                runs = copy.deepcopy(self.control["runs"])
                runs[role][field] = value
                with self.subTest(role=role, field=field), self.assertRaises(ValueError):
                    review.validate_runs(runs, self.control["subject"])

    def test_omissions(self):
        for job in self.files:
            path = self.evidence / (job + ".json")
            path.unlink()
            with self.assertRaisesRegex(ValueError, "job set"):
                self.run_review()
            path.write_bytes(self.files[job])
        with self.assertRaises(ValueError):
            review.inventory(dict(go=self.control["core_builds"]["go"][:-1], other=[]))

    def reject(self, job, change):
        # Even newly hashed transport and measurement records cannot turn
        # an incomplete action into the expected one.
        data = json.loads(self.files[job])
        change(data)
        raw = canonical(data)
        (self.evidence / (job + ".json")).write_bytes(raw)
        record = self.control["jobs"][job]
        mutated = dict(record, artifact_sha256=sha(raw), measured_sha256=sha(raw))
        with self.subTest(job=job), self.assertRaises(ValueError):
            review.check_job(job, list(record["expected"]), mutated, self.control["subject"],
                             self.control["runs"], self.evidence, {}, set())

    def test_bad_results(self):
        for job, record in self.control["jobs"].items():
            for key in ("status", "exit", "cached", "attempt", "runs", "command_sha256", "configuration"):
                value = dict(status="skipped", exit=1, cached=True, attempt=2, runs=2,
                             command_sha256="d"*64, configuration="b"*64)[key]
                first = next(iter(record["expected"]))
                self.reject(job, lambda d: d["actions"][first].update({key: value}))
            self.reject(job, lambda d: d["actions"].popitem())
        for status in ("failure", "cancelled", "skipped", ""):
            self.reject("integration", lambda d: d["identity"].update(outcome=status))

    def test_wrong_source(self):
        for key in ("base", "head", "merge", "tree"):
            self.reject("cmd", lambda d: d["identity"]["source"].update({key: "e"*40}))
        for key in ("runner", "image", "job_id", "artifact", "artifact_id", "checkout", "environment", "os"):
            self.reject("windows-make-shell", lambda d: d["identity"].update({key: "wrong"}))
        for key in ("id", "sha", "sha256", "ref", "attempt"):
            self.reject("cmd-dolt", lambda d: d["identity"]["run"].update({key: "wrong"}))

    def test_partial_coverage(self):
        for job, key in (("proxied", "test doltserver-proxied //cmd/bd:bd_managed_local_test 3"),
                         ("cmd", "test embedded //cmd/bd:bd_embedded_part2_test 50"),
                         ("test", "test ci //cmd/bd:bd_test 1"), ("package-mcp", "pytest"),
                         ("package-npm", "npm run test:all"), (review.SUPPLEMENT, "drive-path"),
                         ("pr-preflight-platforms", "credentials"), ("pure", "test pure //cmd/bd:bd_test 1")):
            self.reject(job, lambda d: d["actions"][key]["cases"].popitem())
        for job, key in (("release-cross", "build windows_arm64 //cmd/bd:bd"),
                         ("windows-make-shell", "cygwin"), ("store", "strict-skip-census"),
                         ("package-npm", "force-both-gates"), ("package-mcp", "make ci-package-mcp")):
            self.reject(job, lambda d: d["actions"].pop(key))

    def test_catalog_omission(self):
        # Removing a case on both sides still fails the reviewed floors.
        for job, key in (("proxied", "test doltserver-proxied //cmd/bd:bd_managed_local_test 1"),
                         ("test", "test ci //internal/storage/schema:schema_test 1")):
            control = copy.deepcopy(self.control)
            data = json.loads(self.files[job])
            record = control["jobs"][job]
            name = next(n for n in data["actions"][key]["cases"] if not n.startswith("TestFixture"))
            del data["actions"][key]["cases"][name]
            del record["expected"][key]["cases"][name]
            raw = canonical(data)
            record["artifact_sha256"] = record["measured_sha256"] = sha(raw)
            path = self.evidence / (job + ".json")
            path.write_bytes(raw)
            with self.subTest(job=job), self.assertRaisesRegex(ValueError, key.split()[2]):
                self.run_review(self.write_control(control))
            path.write_bytes(self.files[job])

    def test_duplicate_identity(self):
        for field in ("artifact_id", "job_id"):
            control = copy.deepcopy(self.control)
            record = control["jobs"]["observe"]["identity"]
            record[field] = control["jobs"]["preflight"]["identity"][field]
            with self.assertRaisesRegex(ValueError, "observe " + field):
                self.run_review(self.write_control(control))

    def test_invalid_transport(self):
        for raw in ('{"a":1,"a":2}', '{"a":NaN}', '{"a":1.0}', '{"a":'):
            with self.assertRaises(ValueError):
                review.decode(raw)
        path = self.evidence / "cmd.json"
        path.write_bytes(self.files["store"])
        with self.assertRaises(ValueError):
            self.run_review()


if __name__ == "__main__":
    unittest.main(verbosity=2)
