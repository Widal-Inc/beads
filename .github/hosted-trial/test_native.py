"""Offline checks for the installed native observation."""
import contextlib
import copy
import hashlib
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest
from unittest import mock

import yaml

import identity
import native
import render_native
import run
import test_trial
import verify

SOURCE = render_native.document()
FLOW = yaml.safe_load(SOURCE)
JOBS = FLOW["jobs"]
GATE = JOBS["native-result"]
LINUX = set("test pure release-cross embedded integration doltserver proxied server-storage "
            "cmd-dolt package-mcp package-npm".split())
WINDOWS = set("test-windows-liveness test-windows-small worktree-remove-windows windows-make-shell "
              "check-doc-freshness-platforms pr-preflight-platforms windows-versioncontrolops".split())
REQUIRED = LINUX | WINDOWS | {"preflight"}


def context(job):
    event, env, checkout = test_trial.context()
    event["action"] = "ready_for_review"
    env["GITHUB_TRIGGERING_ACTOR"] = env["GITHUB_ACTOR"]
    env["GITHUB_WORKFLOW_REF"] = env["GITHUB_WORKFLOW_REF"].replace(identity.WORKFLOW, native.WORKFLOW)
    env.update(GITHUB_JOB=job, RUNNER_OS="Windows" if job in WINDOWS else "Linux")
    return event, env, checkout


def pin(event, env, checkout):
    return identity.pin(event, env, checkout, workflow=native.WORKFLOW, windows_jobs=native.WINDOWS_JOBS)


def inline(step, **env):
    with mock.patch.dict(os.environ, env, clear=True), contextlib.redirect_stdout(io.StringIO()):
        exec(compile(step["run"], "rendered step", "exec"), {})


class Native(unittest.TestCase):
    def test_graph(self):
        self.assertEqual(hashlib.sha256(SOURCE.encode()).hexdigest(), native.WORKFLOW_SHA256)
        self.assertEqual(native.WORKFLOW, ".github/workflows/native-ci.yml")
        self.assertEqual(Path(native.WORKFLOW).read_bytes(), SOURCE.encode())
        self.assertFalse(Path(identity.WORKFLOW).exists())
        self.assertEqual(FLOW["on"], {"pull_request": {
            "types": ["ready_for_review"], "branches": ["release/her-710-4c21dde"]}})
        self.assertEqual(FLOW["env"]["OPT_IN"], "${{ vars.NATIVE_CI_PR_BASE_HEAD }}")
        self.assertEqual(FLOW["permissions"], {"contents": "read"})
        self.assertEqual(JOBS.keys(), REQUIRED | {"native-result"})
        self.assertCountEqual(GATE["needs"], REQUIRED)
        self.assertEqual(GATE["permissions"], {})
        self.assertEqual(GATE["if"], "always() && " + JOBS["preflight"]["if"])
        first = "github.run_attempt == '1' && github.triggering_actor == github.actor"
        self.assertEqual(JOBS["preflight"]["if"], first +
                         " && github.event.action == 'ready_for_review' && "
                         "github.actor == github.event.sender.login && "
                         "github.event.number == github.event.pull_request.number && "
                         "github.event.pull_request.base.repo.private == false && "
                         "github.event.pull_request.head.repo.private == false && " +
                         test_trial.JOBS["preflight"]["if"].replace(
                             "HOSTED_TRIAL_PR_BASE_HEAD", "NATIVE_CI_PR_BASE_HEAD"))
        self.assertEqual(GATE["runs-on"], "ubuntu-24.04")
        self.assertEqual(sum(job["timeout-minutes"] for job in JOBS.values()), 2690)
        self.assertEqual(GATE["steps"][0]["env"], {"RESULTS": "${{ toJSON(needs) }}"})
        self.assertNotIn("uses", GATE["steps"][0])
        for word in ("matrix.", "continue-on-error", "secrets.", "self-hosted", "download-artifact",
                     "actions/cache", "receipt", "BAZEL_REMOTE", "id-token", "write-all",
                     "github.token", "GITHUB_TOKEN", "allow-unsafe-pr-checkout", "HOSTED_TRIAL_PR_BASE_HEAD"):
            self.assertNotIn(word, SOURCE)
        for job in REQUIRED:
            spec = JOBS[job]
            self.assertNotIn("permissions", spec)
            self.assertEqual(spec["runs-on"], "windows-latest" if job in WINDOWS else "ubuntu-24.04")
            if job != "preflight":
                self.assertEqual(spec["needs"], "preflight")
                self.assertEqual(spec["if"], first +
                                 " && needs.preflight.result == 'success' && needs.preflight.outputs.pin != ''")
                self.assertNotIn("outputs", spec)
            steps = spec["steps"]
            self.assertEqual(steps[0]["with"], {"ref": "${{ github.sha }}", "fetch-depth": 2,
                                               "persist-credentials": False})
            self.assertTrue(steps[1]["run"].endswith("native.py check"))
            for step in steps:
                self.assertNotIn("if", step)
                if "uses" in step:
                    if step["uses"].startswith("actions/setup-"):
                        self.assertEqual(step["with"]["token"], "")
                    self.assertRegex(step["uses"], r"^[\w/-]+@[0-9a-f]{40}$")
            if job in LINUX | {identity.WINDOWS}:
                self.assertEqual(sum(s.get("run", "").endswith("native.py execute") for s in steps), 1)
            if job not in WINDOWS:
                self.assertEqual(steps[2]["run"], "bash .github/hosted-trial/setup.sh")

    def test_route(self):
        expected = pin(*context("preflight"))
        for job in REQUIRED:
            event, env, checkout = context(job)
            self.assertEqual(pin(event, env, checkout), expected)
            for key, value in (("OPT_IN", ""), ("GITHUB_RUN_ATTEMPT", "2"), ("RUNNER_ENVIRONMENT", "self-hosted"),
                               ("GITHUB_WORKFLOW_REF", "other"), ("GITHUB_EVENT_NAME", "merge_group"),
                               ("GITHUB_EVENT_NAME", "push"), ("GITHUB_EVENT_NAME", "pull_request_target"),
                               ("GITHUB_SHA", "e"*40), ("RUNNER_OS", "Linux" if job in WINDOWS else "Windows")):
                with self.assertRaises(ValueError):
                    pin(event, {**env, key: value}, checkout)
        for field, value in (("draft", True), ("number", 9)):
            bad = copy.deepcopy(event)
            bad["pull_request"][field] = value
            if field == "number":
                bad[field] = value
            with self.assertRaises(ValueError):
                pin(bad, env, checkout)
        event["pull_request"]["head"]["repo"]["id"] = 3
        with self.assertRaises(ValueError):
            pin(event, env, checkout)

    def test_ready_only(self):
        event, env, checkout = context("preflight")
        for action in ("opened", "synchronize", "reopened", "converted_to_draft", "edited", "closed", ""):
            with self.subTest(action=action), self.assertRaisesRegex(ValueError, "event action"):
                pin(dict(event, action=action), env, checkout)
        # The dormant template keeps its original, disjoint event contract.
        legacy, old_env, _ = test_trial.context()
        with self.assertRaisesRegex(ValueError, "event action"):
            identity.pin(dict(legacy, action="ready_for_review"), old_env, checkout)
        for key, value in (("GITHUB_TRIGGERING_ACTOR", "other"), ("GITHUB_ACTOR", "other"),
                           ("GITHUB_WORKFLOW_SHA", "f"*40), ("GITHUB_BASE_REF", "main"),
                           ("GITHUB_REF", "refs/pull/9/merge"), ("GITHUB_RUN_ATTEMPT", "01"),
                           ("OPT_IN", "16:" + env["OPT_IN"][3:]),
                           ("OPT_IN", env["OPT_IN"].replace("a"*40, "e"*40)),
                           ("OPT_IN", env["OPT_IN"].replace("b"*40, "f"*40))):
            with self.subTest(key=key), self.assertRaises(ValueError):
                pin(event, {**env, key: value}, checkout)
        for path, value in (("sender.type", "Bot"), ("pull_request.user.type", "Bot"),
                            ("repository.private", True), ("pull_request.base.repo.private", True),
                            ("pull_request.head.repo.full_name", "other/beads"),
                            ("pull_request.base.ref", "main")):
            bad = copy.deepcopy(event)
            obj = bad
            *keys, field = path.split(".")
            for key in keys:
                obj = obj[key]
            obj[field] = value
            with self.subTest(path=path), self.assertRaises(ValueError):
                pin(bad, env, checkout)

    def test_installed_identity(self):
        event, env, checkout = context("preflight")
        with tempfile.TemporaryDirectory(dir=".") as tmp:
            payload = Path(tmp) / "event"
            output = Path(tmp) / "output"
            payload.write_text(json.dumps(event))
            env.update(GITHUB_EVENT_PATH=str(payload), GITHUB_OUTPUT=str(output))
            with mock.patch.dict(os.environ, env, clear=True), mock.patch.object(identity, "resources"), \
                    mock.patch.object(identity, "git", side_effect=lambda cmd, *a: checkout if cmd == "show" else ""):
                native.main(["check"])
                binding = pin(event, env, checkout)
                self.assertEqual(output.read_text(), "pin=" + binding + "\n")
                os.environ.update(GITHUB_JOB="test", PREFLIGHT_PIN=binding)
                native.main(["check"])
                with mock.patch.dict(os.environ, GITHUB_RUN_ID="315"), self.assertRaisesRegex(ValueError, "mixed runs"):
                    native.main(["check"])
                with mock.patch.dict(os.environ, GITHUB_RUN_ATTEMPT="2"), self.assertRaises(ValueError):
                    native.main(["check"])
                with mock.patch.object(native, "WORKFLOW_SHA256", "0"*64), self.assertRaisesRegex(ValueError, "workflow drift"):
                    native.main(["check"])

    def test_direct_results(self):
        event, env, checkout = context("native-result")
        results = {name: dict(result="success", outputs={}) for name in REQUIRED}
        results["preflight"]["outputs"]["pin"] = pin(event, env, checkout)

        def gate(data, **changes):
            inline(GATE["steps"][0], RESULTS=json.dumps(data), **{**env, **changes})

        gate(results)
        duplicate = copy.deepcopy(results)
        duplicate["preflight"]["outputs"]["pin"] = pin(event, env, checkout).replace(":314:1:", ":314:2:")
        with self.assertRaises(SystemExit):
            gate(duplicate, GITHUB_RUN_ATTEMPT="2")
        for key in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_SHA", "OPT_IN", "GITHUB_WORKFLOW_REF"):
            with self.assertRaises(SystemExit):
                gate(results, **{key: "other"})
        for data in ([], None, {}, dict(results, unexpected=results["test"])):
            with self.assertRaises(SystemExit):
                gate(data)
        for name in REQUIRED:
            with self.assertRaises(SystemExit):
                gate({k: v for k, v in results.items() if k != name})
            for malformed in (None, [], {}, "success", {"result": "success"}, {"outputs": {"receipt": "ok"}}):
                with self.assertRaises(SystemExit):
                    gate({**results, name: malformed})
            for status in ("skipped", "cancelled", "failure", "SUCCESS", "neutral", "", True, None):
                with self.assertRaises(SystemExit):
                    gate({**results, name: dict(results[name], result=status)})

    def test_outcomes(self):
        for job in REQUIRED:
            *steps, seal = JOBS[job]["steps"]
            expected = " ".join("${{ steps." + s["id"] + ".outcome }}" for s in steps)
            self.assertEqual(seal["env"]["OUTCOMES"], expected)
            values = ["success"] * len(steps)
            inline(seal, OUTCOMES=" ".join(values))
            for i in range(len(steps)):
                for outcome in ("skipped", "failure", "cancelled", ""):
                    with self.assertRaises(SystemExit):
                        inline(seal, OUTCOMES=" ".join(values[:i] + [outcome] + values[i+1:]))

    def test_windows_commands(self):
        original = yaml.safe_load(Path(".github/workflows/pr.yml").read_bytes())["jobs"]
        checked = set()
        for job in WINDOWS - {identity.WINDOWS}:
            by_name = {s.get("name"): s for s in original[job]["steps"]}
            for step in JOBS[job]["steps"]:
                cmd = step.get("run", "")
                if "native.py go " in cmd:
                    key, *flags = shlex.split(cmd)[3:]
                    before = by_name[step["name"]]["run"].replace("${{ matrix.expected_goos }}", "windows")
                    self.assertEqual(["go", "test", *flags], shlex.split(before))
                    self.assertIn(key, native.review.WINDOWS[job])
                    checked.add(key)
                if step.get("id") in ("native", "msys2", "cygwin-test"):
                    self.assertEqual(cmd, by_name[step["name"]]["run"])
        self.assertEqual(checked, native.PACKAGES.keys())
        steps = {s.get("id"): s for s in JOBS["windows-make-shell"]["steps"]}
        self.assertIn("cygwin/cygwin-install-action@", steps["cygwin"]["uses"])
        self.assertIn("Cygwin Make shell smoke passed", steps["cygwin-test"]["run"])
        self.assertEqual(steps["cygwin-test"]["env"], {"CYGWIN_ROOT": "${{ steps.cygwin.outputs.root }}"})

    def test_native_passes(self):
        for key, path in native.PACKAGES.items():
            package = "github.com/steveyegge/beads/" + path
            rows = [dict(Package=package, Action="start")]
            for name in native.CASES[key]:
                self.assertTrue(any("func " + name + "(" in f.read_text() for f in Path(path).glob("*_test.go")), name)
                rows.extend(dict(Package=package, Test=name, Action=act) for act in ("run", "pass"))
            rows.append(dict(Package=package, Action="pass"))
            native.check_go(key, "\n".join(map(json.dumps, rows)))
            for bad in (rows[:1]+rows[-1:], rows[:-1], rows+rows, rows[:2]+rows[3:],
                        [dict(r, Package="other") for r in rows],
                        rows[:2]+[dict(rows[2], Action="skip")]+rows[3:]):
                with self.assertRaises(ValueError):
                    native.check_go(key, "\n".join(map(json.dumps, bad)))

    def test_bazel_commands(self):
        configs = {"test": "ci", "embedded": "embedded", "integration": "integration", "doltserver": "doltserver",
                   "proxied": "doltserver-proxied", "server-storage": "doltserver-integration", "cmd-dolt": "doltserver-cmd"}
        self.assertEqual(sum(sum(verify.targets(k).values()) for k in configs), 733)
        upstream = yaml.safe_load(Path(".github/workflows/bazel.yml").read_bytes())["jobs"]
        original_test = run.test
        for job, config in configs.items():
            source = upstream["bazel-" + job]["steps"]
            self.assertTrue(any(f"bazel test //... --config={config} " in s.get("run", "") for s in source))
            with tempfile.TemporaryDirectory(dir=".") as out, mock.patch.object(run, "run") as call, \
                    mock.patch.object(run, "capture", return_value=""), mock.patch.object(run, "git", return_value=""), \
                    mock.patch.object(run, "check_graph") as graph, mock.patch.object(run, "test") as test:
                run.lane(job, Path(out))
                graph.assert_called_once_with(job, Path(out))
                args = ["//...", "--", "-//cmd/bd:bd_test"] if job == "integration" else ["//..."]
                self.assertEqual(test.call_args_list[0], mock.call(job, Path(out), *args))
                if job in run.SHARDS:
                    shard, = [s["run"] for s in source if "python3 tools/bazel/check_shard_coverage.py" in s.get("run", "")]
                    self.assertEqual(shlex.split(shard)[4:], run.SHARDS[job])
                if job not in ("test", "integration"):
                    census, = [a.args for a in call.call_args_list if "--skip-census" in a.args]
                    self.assertNotIn("--skip-census-report-only", census)
                    self.assertCountEqual([census[i+1] for i, v in enumerate(census) if v == "--label"],
                                          verify.targets(job))
                with mock.patch.object(run.subprocess, "run", side_effect=subprocess.CalledProcessError(1, "bazel")) as proc:
                    with self.assertRaises(subprocess.CalledProcessError):
                        original_test(job, Path(out), *args)
                    argv = proc.call_args.args[0]
                    self.assertEqual(argv[:4], ["bazel", "test", "--config="+config, "--config=fresh"])
                    self.assertEqual(argv[-len(args):], args)

    def test_embedded_union(self):
        with tempfile.TemporaryDirectory(dir=".") as out, contextlib.redirect_stdout(io.StringIO()):
            root = Path(out)
            rows = test_trial.fixture(verify.targets("embedded"), root)
            self.assertEqual(sum("testResult" in row for row in rows), 189)
            for omit in (None, *verify.EMBEDDED):
                bep = root / "embedded.bep"
                bep.write_text("".join(json.dumps(row)+"\n" for row in rows
                                       if not omit or not any(label in str(row) for label in verify.PLAN[omit])))
                if omit:
                    with self.assertRaises(ValueError):
                        verify.verify("embedded", bep, root, "fixture")
                else:
                    verify.verify("embedded", bep, root, "fixture")


if __name__ == "__main__":
    unittest.main(verbosity=2)
