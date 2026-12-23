"""Offline controls for the downstream full qualification and real gate."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import yaml

import full
import userns

FLOW = yaml.safe_load(Path(".github/workflows/pr.yml").read_text())
JOB = FLOW["jobs"]["fork-full"]
GATE = FLOW["jobs"]["ci-gate"]["steps"][1]
OMITTED = {"BAZEL_EMBEDDED", "BAZEL_INTEGRATION", "BAZEL_PROXIED",
           "BAZEL_SERVER_STORAGE", "BAZEL_CMD_DOLT"}


class ForkCoverage(unittest.TestCase):
    def test_graph(self):
        self.assertEqual(JOB["strategy"], {"fail-fast": False, "matrix": {"target": list(full.CELLS)}})
        self.assertEqual(len(set(full.CELLS)), 9)
        self.assertFalse(JOB["strategy"]["fail-fast"])
        self.assertNotIn("continue-on-error", JOB)
        self.assertEqual(JOB["permissions"], {"contents": "read"})
        self.assertEqual(JOB["runs-on"], "ubuntu-24.04")
        self.assertEqual(JOB["steps"][0]["with"], {
            "persist-credentials": False, "ref": "${{ github.sha }}", "fetch-depth": 2})
        self.assertEqual(JOB["steps"][2]["run"], "bash .github/hosted-trial/setup.sh --fork-full")
        self.assertIn("fork-full", FLOW["jobs"]["ci-gate"]["needs"])
        self.assertEqual(GATE["env"]["FORK_FULL"], "${{ needs.fork-full.result }}")
        self.assertEqual(len(JOB["steps"]), 6)
        self.assertTrue(all("if" not in step and "continue-on-error" not in step for step in JOB["steps"][:5]))
        diagnostic = JOB["steps"][5]
        self.assertEqual(diagnostic["if"], "${{ failure() }}")
        self.assertNotIn("continue-on-error", diagnostic)
        self.assertEqual(diagnostic["uses"], JOB["steps"][4]["uses"])
        self.assertEqual(diagnostic["with"]["path"], "${{ runner.temp }}/fork-full/failure")
        self.assertEqual(diagnostic["with"]["if-no-files-found"], "warn")

    def test_userns_grant_is_executable_scoped_and_fail_closed(self):
        unshare = "/usr/bin/unshare"
        sandbox = "/home/runner/.cache/bazel/_bazel_runner/install/0123456789abcdef/linux-sandbox"
        for kind, executable in (("unshare", unshare), ("linux-sandbox", sandbox)):
            with self.subTest(kind=kind):
                policy = userns.profile(kind, executable)
                self.assertIn(f'profile beads-fork-{kind} "{executable}" flags=(unconfined) {{', policy)
                self.assertEqual(policy.count("userns,"), 1)
        for kind, executable in (("unshare", "/usr/bin/*"), ("unshare", "/bin/bash"),
                                 ("linux-sandbox", sandbox.replace("0123456789abcdef", "*")),
                                 ("linux-sandbox", "/usr/bin/linux-sandbox"),
                                 ("linux-sandbox", sandbox + '"'), ("bash", "/bin/bash")):
            with self.assertRaises(ValueError):
                userns.profile(kind, executable)

        # No real sudo invocation or kernel change in this test. Simulate the
        # worker's settings and inspect the exact command and policy input.
        with mock.patch.dict(os.environ, userns.HOSTED_JOB), \
             mock.patch.object(userns.os, "getuid", return_value=1000), \
             mock.patch.object(userns, "RESTRICTION") as restriction, \
             mock.patch.object(userns.subprocess, "run") as run:
            binary = Path(unshare)
            restriction.read_text.return_value = "1\n"
            userns.grant("unshare", binary)
            run.assert_called_once_with(["sudo", "-n", "/usr/sbin/apparmor_parser", "--add", "--skip-cache"],
                                        input=userns.profile("unshare", unshare), text=True, check=True)
            self.assertEqual(restriction.read_text.call_count, 2)
            run.reset_mock()
            restriction.read_text.return_value = "0\n"
            userns.grant("unshare", binary)
            run.assert_not_called()
            restriction.read_text.return_value = "1\n"
            for key in userns.HOSTED_JOB:
                with mock.patch.dict(os.environ, {key: "invalid"}), self.assertRaises(ValueError):
                    userns.grant("unshare", binary)
            run.assert_not_called()
            with mock.patch.object(userns.os, "getuid", return_value=0), self.assertRaises(ValueError):
                userns.grant("unshare", binary)
            run.assert_not_called()
            run.side_effect = subprocess.CalledProcessError(1, "apparmor_parser")
            with self.assertRaises(subprocess.CalledProcessError):
                userns.grant("unshare", binary)
            run.side_effect = None
            restriction.read_text.side_effect = ["1\n", "0\n"]
            with self.assertRaisesRegex(ValueError, "restriction changed"):
                userns.grant("unshare", binary)

    def test_setup_retains_both_isolation_probes(self):
        setup = Path(".github/hosted-trial/setup.sh").read_text()
        self.assertLess(setup.index("userns.py unshare /usr/bin/unshare"),
                        setup.index("unshare --user --map-root-user --net -- bash"))
        self.assertLess(setup.index('install_base="$(bazel info install_base)"'),
                        setup.index('userns.py linux-sandbox "$install_base/linux-sandbox"'))
        self.assertLess(setup.index('userns.py linux-sandbox "$install_base/linux-sandbox"'),
                        setup.index('"$install_base/linux-sandbox" -N -- "$trial/probe"'))
        self.assertIn("test --strategy=TestRunner=linux-sandbox --sandbox_default_allow_network=false", setup)

    def test_preflight_requires_event_merge_parents(self):
        # Clone via file:// so Git honors the depth, just as checkout does.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / "source"
            source.mkdir()
            env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
            env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)

            def git(repo, *args):
                return subprocess.check_output(
                    ["git", "-C", str(repo), *args], env=env, text=True, stderr=subprocess.PIPE).strip()

            git(source, "init", "-b", "base")
            git(source, "config", "user.name", "Fixture")
            git(source, "config", "user.email", "fixture@example.invalid")
            git(source, "commit", "--allow-empty", "-m", "common")
            git(source, "switch", "-c", "head")
            git(source, "commit", "--allow-empty", "-m", "head")
            head_sha = git(source, "rev-parse", "HEAD")
            git(source, "switch", "base")
            git(source, "commit", "--allow-empty", "-m", "base")
            base_sha = git(source, "rev-parse", "HEAD")
            git(source, "merge", "--no-ff", "-m", "event merge", "head")
            merge_sha = git(source, "rev-parse", "HEAD")

            repo = {"id": full.REPO_ID, "private": False}
            event = root / "event.json"
            event.write_text(json.dumps({
                "repository": repo,
                "pull_request": {"base": {"repo": repo, "sha": base_sha},
                                 "head": {"repo": repo, "sha": head_sha}},
            }))
            event_env = dict(GITHUB_EVENT_PATH=str(event), GITHUB_EVENT_NAME="pull_request",
                             GITHUB_REPOSITORY_ID=str(full.REPO_ID), GITHUB_SHA=merge_sha,
                             RUNNER_ENVIRONMENT="github-hosted", RUNNER_OS="Linux",
                             RUNNER_ARCH="X64", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="1")

            for depth in (1, 2):
                with self.subTest(depth=depth):
                    checkout = root / f"depth-{depth}"
                    git(root, "clone", "--depth", str(depth), source.as_uri(), str(checkout))
                    git(checkout, "checkout", "--detach", merge_sha)
                    with mock.patch.dict(os.environ, event_env), \
                         mock.patch.object(full, "git", side_effect=lambda *args: git(checkout, *args)), \
                         mock.patch.object(full, "resources") as resources:
                        if depth == 1:
                            with self.assertRaisesRegex(ValueError, "checkout is not the event merge"):
                                full.preflight()
                            resources.assert_not_called()
                        else:
                            full.preflight()
                            resources.assert_called_once_with()
                            with mock.patch.dict(os.environ, GITHUB_SHA=head_sha):
                                with self.assertRaisesRegex(ValueError, "checkout is not the event merge"):
                                    full.preflight()

    def test_gate(self):
        with tempfile.TemporaryDirectory() as tmp:
            event = Path(tmp) / "event.json"
            event.write_text('{"repository":{"id":1478909940},"pull_request":'
                             '{"head":{"repo":{"id":1478909940}},"base":{"repo":{"id":1478909940}}}}')
            gate_script = Path(tmp) / "gate.sh"
            gate_script.write_text(GATE["run"])
            env = dict(os.environ, GITHUB_REPOSITORY_ID="1478909940", GITHUB_REPOSITORY="Widal-Inc/beads",
                       GITHUB_EVENT_NAME="pull_request", GITHUB_EVENT_PATH=str(event),
                       BAZEL_CMD_DOLT_REQUIRED="true", BAZEL_CALL="success", BAZEL_RBE_MODE="local",
                       BAZEL_RBE_ENABLED="false", BAZEL_DOLT_TIERS="on", SCOPE_DOLT_TIERS="on",
                       SCOPE_LINUX="true", SCOPE_PLATFORMS="true", SCOPE_ADVISORY="true", SCOPE_RESULT="success",
                       FORK_FULL="success")
            for key, value in GATE["env"].items():
                if not value.startswith("${{"):
                    env[key] = value
            for key in env["CI_GATE_REQUIRED"].split():
                if key not in ("SCOPE", "BAZEL", "BAZEL_REMOTE"):
                    env[key] = "skipped" if key in OMITTED else "success"
            env["BAZEL_CMD_DOLT"] = "skipped"

            def evaluate(overrides, expected):
                result = subprocess.run(["bash", "-eo", "pipefail", str(gate_script)],
                                        env=dict(env, **overrides), text=True, capture_output=True)
                self.assertEqual(result.returncode == 0, expected, result.stdout + result.stderr)
                return result.stdout

            self.assertIn("ok: FORK_FULL=success", evaluate({}, True))
            for status in ("", "failure", "cancelled", "skipped"):
                evaluate({"FORK_FULL": status}, False)
                for required in ("BAZEL_TEST", "BAZEL_PURE", "BAZEL_RELEASE_CROSS", "BAZEL_DOLTSERVER",
                                 "PACKAGE_MCP", "PACKAGE_NPM", "FAST_CHECKS", "CHECK_DOC_FLAGS",
                                 "WINDOWS_MAKE_SHELL", "BAZEL_CALL"):
                    evaluate({required: status}, False)
            for invalid in ({"GITHUB_REPOSITORY_ID": "1"}, {"GITHUB_EVENT_NAME": "merge_group"},
                            {"GITHUB_EVENT_PATH": "/dev/null"}, {"BAZEL_RBE_ENABLED": "true"},
                            {"BAZEL_DOLT_TIERS": "off"}, {"BAZEL_RBE_MODE": "cache"},
                            {"BAZEL_CMD_DOLT_REQUIRED": "false"}, {"SCOPE_DOLT_TIERS": "off"}):
                evaluate(invalid, False)
            event.write_text(event.read_text().replace('"head":{"repo":{"id":1478909940', '"head":{"repo":{"id":1'))
            evaluate({}, False)
            upstream = {"GITHUB_REPOSITORY_ID": "1", "GITHUB_REPOSITORY": "gastownhall/beads",
                        "GITHUB_REPOSITORY_OWNER_ID": "255961667"}
            evaluate(upstream, False)
            remote = dict(upstream, BAZEL_RBE_MODE="remote", BAZEL_RBE_ENABLED="true", FORK_FULL="skipped")
            remote.update(dict.fromkeys(OMITTED, "success"))
            evaluate(remote, True)
            for lane in OMITTED:
                evaluate(dict(remote, **{lane: "skipped"}), False)

    def test_census_only_allows_actual_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "test.xml"
            for body, expected in ((f'<testcase name="{full.CA_CASE}"/>', True),
                                   (f'<testcase name="{full.CA_CASE}"><skipped/></testcase>', False)):
                path.write_text(f"<testsuite>{body}</testsuite>")
                with mock.patch.object(full, "testlog_xmls", return_value=[path]):
                    census = full.census("http", Path(tmp))
                    self.assertEqual(full.CA_SKIP not in census.read_text().splitlines(), expected)
            path.write_text('<testsuite><testcase name="TestDifferent"/></testsuite>')
            with mock.patch.object(full, "testlog_xmls", return_value=[path]):
                with self.assertRaises(ValueError):
                    full.census("http", Path(tmp))

    def test_preserve_failed_shard_outputs(self):
        label = "//internal/httpclient:httpclient_test"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out, logs = root / "out", root / "logs"
            out.mkdir()
            (out / "integration.log").write_text("complete console\n")
            events = []
            for shard, status in ((1, "PASSED"), (2, "FAILED")):
                path = logs / "internal/httpclient/httpclient_test" / f"shard_{shard}_of_2"
                path.mkdir(parents=True)
                (path / "test.log").write_text(f"shard {shard} log\n")
                (path / "test.xml").write_text(f"<testsuite name='{shard}'/>\n")
                events.append({"id": {"testResult": {"label": label, "shard": shard}},
                               "testResult": {"status": status}})
            (out / "integration.bep").write_text("\n".join(map(json.dumps, events)))
            full.preserve_failure("integration", out, logs)
            failure = out / "failure"
            self.assertEqual((failure / "integration.log").read_text(), "complete console\n")
            copied = {str(path.relative_to(failure)): path.read_text()
                      for path in failure.rglob("test.*")}
            self.assertEqual(copied, {
                "internal/httpclient/httpclient_test/shard_2_of_2/test.log": "shard 2 log\n",
                "internal/httpclient/httpclient_test/shard_2_of_2/test.xml": "<testsuite name='2'/>\n",
            })

    def test_failed_lane_keeps_original_failure_and_console(self):
        error = subprocess.CalledProcessError(3, ["bazel", "test"])
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, RUNNER_TEMP=tmp):
            def execute(cell, out, *selection):
                (out / f"{cell}.log").write_text("complete failure console\n")
                raise error

            with mock.patch.object(full, "capture", return_value=""), \
                 mock.patch.object(full, "check_graph"), \
                 mock.patch.object(full, "test", side_effect=execute), \
                 mock.patch.object(full, "run") as run:
                with self.assertRaises(subprocess.CalledProcessError) as raised:
                    full.execute("integration")
                self.assertIs(raised.exception, error)
                run.assert_not_called()
            path = Path(tmp) / "fork-full/failure/integration.log"
            self.assertEqual(path.read_text(), "complete failure console\n")

    def test_validation_errors_stop_lane(self):
        for cell in full.CELLS:
            for failed_step in ("check_graph", "test"):
                with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, RUNNER_TEMP=tmp):
                    with mock.patch.object(full, "capture", return_value=""), \
                         mock.patch.object(full, "check_graph") as graph, \
                         mock.patch.object(full, "test") as execute, \
                         mock.patch.object(full, "socat_path", return_value="/bin"), \
                         mock.patch.object(full, "run") as run:
                        {"check_graph": graph, "test": execute}[failed_step].side_effect = ValueError("incomplete lane")
                        with self.assertRaisesRegex(ValueError, "incomplete lane"):
                            full.execute(cell)
                        run.assert_not_called()


if __name__ == "__main__":
    unittest.main(verbosity=2)
