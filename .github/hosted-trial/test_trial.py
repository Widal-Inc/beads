"""Offline only. No Bazel or hosted results are produced by these tests."""
import ast
import contextlib
import copy
import hashlib
import io
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import yaml

import identity
import run
import verify
from verify import HERE, PLAN, MANAGED, testlog_xmls

WORKFLOW = yaml.safe_load((HERE / "workflow.yml").read_text())
JOBS = WORKFLOW["jobs"]
CELLS = set(PLAN) | {identity.WINDOWS, "pure", "release-cross", "package-mcp", "package-npm"}


def context():
    repo = dict(id=1478909940, full_name=identity.REPO, private=False)
    actor = dict(login="example", type="User")
    base, head, merge, tree = (c * 40 for c in "abcd")
    pr = dict(number=15, draft=False, user=actor, head=dict(sha=head, repo=repo.copy()),
              base=dict(sha=base, repo=repo.copy(), ref="release/her-710-4c21dde"))
    event = dict(number=15, action="synchronize", repository=repo, sender=actor, pull_request=pr)
    env = dict(GITHUB_REPOSITORY=identity.REPO, GITHUB_REPOSITORY_ID="1478909940",
               GITHUB_EVENT_NAME="pull_request", GITHUB_REF="refs/pull/15/merge",
               GITHUB_SHA=merge, GITHUB_WORKFLOW_SHA=merge, GITHUB_RUN_ID="314",
               GITHUB_WORKFLOW_REF=f"{identity.REPO}/{identity.WORKFLOW}@refs/pull/15/merge",
               GITHUB_RUN_ATTEMPT="1", GITHUB_ACTOR="example", RUNNER_ENVIRONMENT="github-hosted",
               RUNNER_ARCH="X64", RUNNER_OS="Linux", GITHUB_BASE_REF=pr["base"]["ref"],
               OPT_IN=f"15:{base}:{head}")
    return event, env, f"{merge} {tree} {base} {head}"


class NetworkProbe(unittest.TestCase):
    loopback = {"ifname": "lo", "flags": ["LOOPBACK", "UP", "LOWER_UP"], "operstate": "UNKNOWN"}
    unreachable = "RTNETLINK answers: Network is unreachable"

    def setUp(self):
        # Run the generated probe with a simulated host sysfs view and ip. Never run setup,
        # unshare, or a route query against the machine hosting these tests.
        tmp = tempfile.TemporaryDirectory(dir=".")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        (self.root / "python3").symlink_to(sys.executable)
        (self.root / "bash").symlink_to("/bin/bash")
        ls = self.root / "ls"
        ls.write_text('#!/bin/sh\necho "eth0 lo"\n')
        ls.chmod(0o700)
        self.probe = self.root / "probe"
        setup = (HERE / "setup.sh").read_text()
        body = setup.split("""cat > "$trial/probe" <<'EOF'\n""", 1)[1]
        self.probe.write_text(body.split("\nEOF\n", 1)[0] + "\n")
        self.probe.chmod(0o700)
        ip = self.root / "ip"
        ip.write_text("""#!/bin/sh
case "$*" in
  "-j link show") echo "$LINKS"; printf %s "$LINK_ERROR" >&2; exit "$LINK_RC" ;;
  "route get 1.1.1.1") printf %s "$ROUTE"; echo "$ROUTE_ERROR" >&2; exit "$ROUTE_RC" ;;
  *) exit 127 ;;
esac
""")
        ip.chmod(0o700)

    def run_probe(self, **changes):
        env = dict(PATH=str(self.root), LINKS=json.dumps([self.loopback]), LINK_RC="0",
                   ROUTE_RC="2", ROUTE_ERROR=self.unreachable)
        return subprocess.run([self.probe], env={**env, **changes}, capture_output=True)

    def test_isolated_loopback(self):
        result = self.run_probe()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_invalid_links(self):
        for rows in ([], [self.loopback, {"ifname": "eth0"}], [dict(self.loopback, ifname="eth0")],
                     [dict(self.loopback, flags=["LOOPBACK", "LOWER_UP"])],
                     [dict(self.loopback, flags=["UP"])], [dict(self.loopback, flags="LOOPBACK UP")],
                     [dict(self.loopback, flags=["LOOPBACK", "UP", None])], [{}], self.loopback):
            with self.subTest(rows=rows):
                self.assertNotEqual(self.run_probe(LINKS=json.dumps(rows)).returncode, 0)

    def test_tool_and_route_failures(self):
        duplicate = '[{"ifname":"eth0","ifname":"lo","flags":["UP","LOOPBACK"]}]'
        nonfinite = json.dumps([dict(self.loopback, mtu=float("nan"))])
        for changes in (dict(LINKS="["), dict(LINKS=duplicate), dict(LINKS=nonfinite), dict(LINK_RC="1"),
                        dict(LINK_ERROR="incomplete"), dict(ROUTE="unexpected output"),
                        dict(ROUTE_RC="0", ROUTE="1.1.1.1 dev eth0", ROUTE_ERROR=""),
                        dict(ROUTE_RC="1"), dict(ROUTE_ERROR="Operation not permitted")):
            with self.subTest(changes=changes):
                self.assertNotEqual(self.run_probe(**changes).returncode, 0)


class Routing(unittest.TestCase):
    def test_contract(self):
        self.assertEqual(identity.digest(HERE / "plan.json"), identity.PLAN)
        self.assertEqual(WORKFLOW[True], {"pull_request": {
            "types": ["opened", "synchronize", "reopened"], "branches": ["release/her-710-4c21dde"]}})
        self.assertEqual(WORKFLOW["permissions"], {"contents": "read"})
        self.assertEqual(set(JOBS), CELLS | {"preflight", "observe"})
        self.assertEqual(set(JOBS["observe"]["needs"]), CELLS | {"preflight"})
        self.assertEqual(JOBS["observe"]["if"], "always() && " + JOBS["preflight"]["if"])
        self.assertEqual(sum(j["timeout-minutes"] for j in JOBS.values()), 3560)
        for job, spec in JOBS.items():
            self.assertEqual(spec["runs-on"], "windows-latest" if job == identity.WINDOWS else "ubuntu-24.04")
            self.assertNotIn("continue-on-error", spec)
            if job == "observe":
                self.assertEqual(spec["permissions"], {})
                continue
            self.assertNotIn("permissions", spec)
            checkout = spec["steps"][0]
            self.assertEqual(checkout["with"], {"ref": "${{ github.sha }}", "fetch-depth": 2,
                                                "persist-credentials": False})
            for step in spec["steps"]:
                self.assertNotIn("continue-on-error", step)
                if "uses" in step:
                    self.assertRegex(step["uses"], r"^actions/(checkout|setup-go|setup-node|setup-python|upload-artifact)@[0-9a-f]{40}$")
            if job in CELLS:
                self.assertEqual(spec["needs"], "preflight")
                self.assertEqual(spec["if"], "needs.preflight.result == 'success' && needs.preflight.outputs.pin != ''")
                if job == identity.WINDOWS:
                    self.assertEqual([s.get("id") for s in spec["steps"]], [None, "identity", None, "seal"])
                    self.assertEqual(spec["steps"][-1]["run"], "python .github/hosted-trial/run.py")
                else:
                    self.assertEqual(spec["steps"], JOBS["test"]["steps"])

    def test_identity(self):
        event, env, checkout = context()
        windows = dict(env, GITHUB_JOB=identity.WINDOWS, RUNNER_OS="Windows")
        self.assertEqual(identity.pin(event, windows, checkout), identity.pin(event, env, checkout))
        for bad in (dict(env, RUNNER_OS="Windows"), dict(windows, RUNNER_OS="Linux"),
                    dict(windows, GITHUB_RUN_ID=""), dict(windows, GITHUB_RUN_ATTEMPT="2")):
            with self.assertRaises(ValueError):
                identity.pin(event, bad, checkout)
        for key in env:
            with self.assertRaises(ValueError, msg=key):
                identity.pin(event, {**env, key: ""}, checkout)
        for change in ("push", "merge_group", "pull_request_target", "workflow_dispatch"):
            with self.assertRaises(ValueError):
                identity.pin(event, dict(env, GITHUB_EVENT_NAME=change), checkout)
        for bad in (checkout[:-1], checkout.replace("b", "a"), checkout + " " + "f"*40):
            with self.assertRaises(ValueError):
                identity.pin(event, env, bad)
        for where in ("head", "base"):
            for field, value in (("id", 1), ("private", True), ("full_name", "example/beads")):
                bad = copy.deepcopy(event)
                bad["pull_request"][where]["repo"][field] = value
                with self.assertRaises(ValueError):
                    identity.pin(bad, env, checkout)
        for bad in (dict(event, number=9), dict(event, sender=dict(login="dependabot[bot]", type="Bot")),
                    dict(event, action="closed")):
            with self.assertRaises(ValueError):
                identity.pin(bad, env, checkout)

    def test_real_collector(self):
        event, env, checkout = context()
        pin = identity.pin(event, env, checkout)
        jobs = {"preflight": dict(result="success", outputs=dict(pin=pin))}
        for job in CELLS:
            receipt = hashlib.sha256(f"{pin}:{job}".encode()).hexdigest()
            jobs[job] = dict(result="success", outputs=dict(receipt=receipt))
        code = compile(JOBS["observe"]["steps"][0]["run"], "collector", "exec")

        def collect(results, **extra):
            data = dict(env, EXPECTED=env["OPT_IN"], RESULTS=json.dumps(results))
            with mock.patch.dict("os.environ", {**data, **extra}), contextlib.redirect_stdout(io.StringIO()):
                exec(code, {})

        collect(jobs)
        for job in jobs:
            bad = jobs.copy()
            del bad[job]
            with self.assertRaises(SystemExit):
                collect(bad)
            for status in ("skipped", "failure", "cancelled", ""):
                with self.assertRaises(SystemExit):
                    collect({**jobs, job: dict(jobs[job], result=status)})
            with self.assertRaises((SystemExit, KeyError)):
                collect({**jobs, job: dict(result="success", outputs={})})
        for key in ("GITHUB_SHA", "GITHUB_WORKFLOW_REF", "GITHUB_WORKFLOW_SHA",
                    "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "OPT_IN"):
            with self.assertRaises(SystemExit):
                collect(jobs, **{key: "stale"})
        with self.assertRaises(SystemExit):
            collect(dict(jobs, test=jobs["integration"]))


def fixture(plan, logs):
    events = [{"id": {"started": {}}, "started": dict(uuid="fixture", command="test", buildToolVersion="9.3.1")}]
    for label, count in plan.items():
        events.append(dict(id=dict(targetConfigured=dict(label=label)), configured=dict(targetKind="sh_test rule")))
        target = dict(label=label, configuration=dict(id="a"*64))
        events.append(dict(id=dict(targetCompleted=target), completed=dict(success=True)))
        for shard, name in enumerate(testlog_xmls(str(logs), label, count), 1):
            path = Path(name)
            path.parent.mkdir(parents=True, exist_ok=True)
            names = verify.managed_names(shard) if label == MANAGED else ["TestExample"]
            path.write_text("<testsuite>" + "".join(f'<testcase name="{n}"/>' for n in names) + "</testsuite>")
            result = dict(status="PASSED", executionInfo=dict(strategy="linux-sandbox"),
                          testActionOutput=[dict(name="test.xml", uri=path.absolute().as_uri())])
            events.append(dict(id=dict(testResult=dict(target, run=1, attempt=1, shard=shard)), testResult=result))
        events.append(dict(id=dict(testSummary=target), testSummary=dict(
            overallStatus="PASSED", attemptCount=1, shardCount=count if count > 1 else 0)))
    events.append(dict(id=dict(buildFinished={}), finished=dict(exitCode=dict(name="SUCCESS"))))
    return events


class Evidence(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(dir=".")
        self.addCleanup(temp.cleanup)
        self.logs = Path(temp.name)
        self.bep = self.logs / "events"

    def check(self, rows, job="proxied"):
        self.bep.write_text("".join(json.dumps(row)+"\n" for row in rows))
        with contextlib.redirect_stdout(io.StringIO()):
            verify.verify(job, self.bep, self.logs, "fixture")

    def test_all_733(self):
        self.assertEqual(sum(sum(p.values()) for p in PLAN.values()), 733)
        for job, plan in PLAN.items():
            rows = fixture(plan, self.logs)
            self.check(rows, job)
            for bad in (rows[:-1], rows[:-3]+rows[-2:], rows[:-2]+rows[-1:], rows+rows[-1:]):
                with self.assertRaises(ValueError, msg=job):
                    self.check(bad, job)

    def test_managed_omission_and_census(self):
        rows = fixture(PLAN["proxied"], self.logs)
        with self.assertRaises(ValueError):
            self.check([r for r in rows if MANAGED not in str(r)])
        self.check(rows)
        args = ["python3", "tools/bazel/check_testcases.py", "--bep", str(self.bep),
                "--testlogs", str(self.logs), "--label", MANAGED, "--skip-census", "tools/bazel/skip_census.txt"]
        subprocess.run(args, check=True, capture_output=True)
        path = Path(testlog_xmls(str(self.logs), MANAGED, 3)[0])
        good = path.read_text()
        path.write_text(good.replace("/>", "><skipped/></testcase>", 1))
        rejected = subprocess.run(args, text=True, capture_output=True)
        self.assertEqual(rejected.returncode, 1)
        self.assertIn("FAIL:", rejected.stderr)
        for xml in ("<testsuite/>", good.replace("Test", "TestOther", 1),
                    good.replace("/>", "><failure/></testcase>", 1)):
            path.write_text(xml)
            with self.assertRaises(ValueError):
                self.check(rows)

    def test_bad_actions(self):
        rows = fixture(PLAN["proxied"], self.logs)
        for field, value in (("status", "FAILED"), ("cachedLocally", True),
                             ("executionInfo", dict(strategy="remote")),
                             ("executionInfo", dict(strategy="linux-sandbox", cachedRemotely=True))):
            bad = copy.deepcopy(rows)
            bad[3]["testResult"][field] = value
            with self.assertRaises(ValueError):
                self.check(bad)
        for field, value in (("attempt", 2), ("run", 2), ("shard", 0), ("configuration", dict(id="b"*64))):
            bad = copy.deepcopy(rows)
            bad[3]["id"]["testResult"][field] = value
            with self.assertRaises(ValueError):
                self.check(bad)
        with self.assertRaises(ValueError):
            self.check(rows + [rows[3]])

    def test_inventory_against_source(self):
        # Independent offline cross-check. Only cquery can establish real expansion.
        rows = []
        for name in subprocess.check_output(["git", "ls-files", "*BUILD.bazel"], text=True).splitlines():
            path = Path(name)
            pkg = path.parent.as_posix() if path.parent != Path(".") else ""
            for node in ast.parse(path.read_text()).body:
                if not isinstance(node, ast.Expr) or not isinstance(node.value, ast.Call):
                    continue
                rule = ast.unparse(node.value.func)
                if not rule.endswith("_test"):
                    continue
                self.assertIn(rule, ("go_test", "sh_test"))
                attrs = {k.arg: ast.literal_eval(k.value) for k in node.value.keywords
                         if k.arg in ("name", "tags", "shard_count")}
                label = "//" + pkg + ":" + attrs["name"]
                rows.append((label, attrs.get("shard_count", -1), attrs.get("tags", [])))
        corpus = ast.literal_eval(re.search(r"(?ms)^_CORPUS = (\[.*?^\])",
                                           Path("tests/migration/BUILD.bazel").read_text())[1])
        catalog = json.loads(Path("scripts/migration-test/release-catalog.json").read_text())["versions"]
        window = int(re.search(r"window = (\d+)", Path("tests/upgrade_smoke/BUILD.bazel").read_text())[1])
        versions = [v["version"] for v in catalog if v.get("github_release", {}).get("linux_amd64_asset")]
        for prefix, selected in (("migration:historical_upgrade", corpus),
                                 ("upgrade_smoke:upgrade_smoke", versions[-window:])):
            for version in selected:
                rows.append((f"//tests/{prefix}_{version.replace('.', '_')}_test", 1, ["pr-core-only"]))
        for cell in PLAN:
            verify.configured(cell, rows)

    def test_replay(self):
        label = "//internal/storage/schema:schema_test"
        name = "TestIgnoredWispReplay"
        rows = fixture({label: 1}, self.logs)
        rows[1]["configured"]["targetKind"] = "go_test rule"
        path = Path(testlog_xmls(str(self.logs), label, 1)[0])
        xml = f'<testsuite><testcase name="{name}"/></testsuite>'
        log = f"=== RUN   {name}\n--- PASS: {name} (1.25s)\nPASS\n"
        outputs = rows[3]["testResult"]["testActionOutput"]
        log_path = path.with_name("test.log")
        log_path.write_text(log)
        outputs.append(dict(name="test.log", uri=log_path.absolute().as_uri()))
        for content in (xml.replace(name, "TestOther"), xml.replace("/>", "><skipped/></testcase>"),
                        xml.replace("/>", ' status="notrun"/>'), xml.replace("/>", ' result="skipped"/>'),
                        xml.replace("/>", f'/><testcase name="{name}"/>'), "<testsuite/>"):
            path.write_text(content)
            with self.assertRaises(ValueError):
                self.check(rows, "replay")
        path.write_text(xml)
        for content in ("", log*2, log.replace("PASS:", "SKIP:"), log + f"    --- SKIP: {name}/sub\n"):
            log_path.write_text(content)
            with self.assertRaises(ValueError):
                self.check(rows, "replay")
        log_path.write_text(log)
        self.check(rows, "replay")
        for stale in ("other-run", ""):
            rows[0]["started"]["uuid"] = stale
            with self.assertRaises(ValueError):
                self.check(rows, "replay")
        rows[0]["started"]["uuid"] = "fixture"
        outputs.pop()
        with self.assertRaises(ValueError):
            self.check(rows, "replay")
        with mock.patch.object(run, "test") as tests, mock.patch.object(run, "run"), \
                mock.patch.object(run, "capture", return_value=""), mock.patch.object(run, "check_graph"):
            run.lane("doltserver", self.logs)
        self.assertEqual(tests.call_args_list, [
            mock.call("doltserver", self.logs, "//..."),
            mock.call("replay", self.logs, label, f"--test_filter=^{name}$",
                      "--test_arg=-test.short=false", "--test_env=BEADS_TEST_SKIP=",
                      "--test_env=BEADS_TEST_DOLT_SERVER=local", "--test_env=BEADS_TEST_REQUIRE_DOLT_CONTAINER=1",
                      "--test_output=all")])

    def test_drive_path(self):
        name = "TestDirToFileURLWindowsDrivePathCanonical"
        package = "github.com/steveyegge/beads/internal/storage/versioncontrolops"
        rows = [dict(Package=package, Action="start"),
                *(dict(Package=package, Test=name, Action=a) for a in ("run", "output", "pass")),
                dict(Package=package, Action="pass")]

        def probe(events, platform="windows\namd64"):
            raw = "\n".join(map(json.dumps, events))
            with mock.patch.object(run.os, "name", "nt"), contextlib.redirect_stdout(io.StringIO()), \
                    mock.patch.object(run, "capture", side_effect=[platform, raw]) as capture:
                run.drive_path()
                capture.assert_called_with("go", "test", "-json", "-tags", "gms_pure_go", "-count=1",
                                           "-run", f"^{name}$", "./internal/storage/versioncontrolops")
        probe(rows)
        with self.assertRaises(ValueError):
            probe(rows, "linux\namd64")
        for bad in ([], rows[1:], rows[:-1], rows[:1]+rows[-1:], rows*2,
                    [dict(r, Package="other") for r in rows],
                    rows[:3]+[dict(rows[3], Test="TestOther")]+rows[4:],
                    rows[:3]+[dict(rows[3], Action="skip")]+rows[4:]):
            with self.assertRaises(ValueError):
                probe(bad)

    def test_pure_and_startup(self):
        path = self.logs / "test.xml"
        path.write_text("<testsuite/>")
        verify.xml_check(path, "startup", next(iter(verify.START)), 1, "go_test rule")
        cases = verify.pure_pattern()[6:-1].split("|")
        xml = "".join(f'<testcase name="Test{n}"/>' for n in cases)
        path.write_text(f"<testsuite>{xml}</testsuite>")
        verify.xml_check(path, "pure", verify.PURE, 1, "go_test rule")
        path.write_text(f"<testsuite>{xml.replace('/>', '><skipped/></testcase>', 1)}</testsuite>")
        with self.assertRaises(ValueError):
            verify.xml_check(path, "pure", verify.PURE, 1, "go_test rule")

    def test_integration_exempts_only_the_exact_dolt_container_test_set(self):
        label, names = next(iter(verify.NEEDS_DOLT_CONTAINER.items()))
        path = self.logs / "test.xml"

        def write(cases, skipped=True):
            body = "<skipped/>" if skipped else ""
            xml = "".join(f'<testcase name="{n}">{body}</testcase>' for n in cases)
            path.write_text(f"<testsuite>{xml}</testsuite>")

        write(sorted(names))
        verify.xml_check(path, "integration", label, 1, "go_test rule")
        # Not exempt elsewhere, for another label, or when the test set drifts.
        with self.assertRaises(ValueError):
            verify.xml_check(path, "test", label, 1, "go_test rule")
        with self.assertRaises(ValueError):
            verify.xml_check(path, "integration", "//internal/other:other_test", 1, "go_test rule")
        for bad in (sorted(names)[1:], sorted(names) + ["TestExtra"], ["TestRenamed"]):
            write(bad)
            with self.assertRaises(ValueError):
                verify.xml_check(path, "integration", label, 1, "go_test rule")
        # A failure is never exempt, and a run that passes needs no exemption.
        path.write_text('<testsuite failures="1"><testcase name="TestLargeDolt"><failure/></testcase></testsuite>')
        with self.assertRaises(ValueError):
            verify.xml_check(path, "integration", label, 1, "go_test rule")
        write(sorted(names), skipped=False)
        verify.xml_check(path, "integration", label, 1, "go_test rule")

    def test_configured_union(self):
        rows = [(f"@@{label}", n, ["embedded"]) for k in verify.EMBEDDED for label, n in PLAN[k].items()]
        verify.configured("cmd", rows)
        for bad in (rows[:-1], rows+rows, rows+[("//pkg:new", 3, ["embedded"])]):
            with self.assertRaises(ValueError):
                verify.configured("cmd", bad)

    def test_configured_query_scopes_all_discovered_tests(self):
        # The plan is the expectation, never the source of the query universe.
        # A newly added test must be analyzed and rejected as coverage drift.
        expected = {label: n for part in verify.EMBEDDED for label, n in PLAN[part].items()}

        def result(label, count, tags):
            return {"target": {"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test",
                    "attribute": [{"name": "shard_count", "type": "INTEGER", "intValue": count},
                                  {"name": "tags", "type": "STRING_LIST", "stringListValue": tags}]}}}

        results = [result(label, count, ["embedded"]) for label, count in expected.items()]
        results.append(result("//pkg:unrelated_test", -1, []))
        labels = [row["target"]["rule"]["name"] for row in results]
        raw = json.dumps({"results": results})
        with tempfile.TemporaryDirectory(dir=self.logs) as tmp:
            out = Path(tmp)
            with mock.patch.object(verify.subprocess, "check_output",
                                   side_effect=["\n".join(labels), raw]) as commands:
                verify.check_graph("cmd", out)
            query, cquery = [call.args[0] for call in commands.call_args_list]
            self.assertEqual(query, ["bazel", "query", 'kind(".*_test rule", //...)', "--output=label"])
            self.assertEqual(cquery[2], "config(set(" + " ".join(labels) + "), target)")
            self.assertIn("--universe_scope=" + ",".join(labels), cquery)
            self.assertIn("--output=jsonproto", cquery)
            self.assertNotIn("//...", cquery)
            self.assertEqual((out / "configured.json").read_text(), raw)

            extra = result("//pkg:new_test", 3, ["embedded"])
            with mock.patch.object(verify.subprocess, "check_output", side_effect=[
                    "\n".join(labels + ["//pkg:new_test"]), json.dumps({"results": results + [extra]})]):
                with self.assertRaisesRegex(ValueError, "configured graph drift"):
                    verify.check_graph("cmd", out)

        for bad in (results[:-1], results + [results[0]], results + [extra]):
            with self.assertRaises(ValueError):
                verify.configured_rows(json.dumps({"results": bad}), set(labels))
        unresolved = copy.deepcopy(results)
        unresolved[0]["target"]["rule"]["attribute"][1]["selectorList"] = {}
        with self.assertRaises(ValueError):
            verify.configured_rows(json.dumps({"results": unresolved}), set(labels))

    def test_package_commands(self):
        for cell in ("package-npm", "package-mcp"):
            with tempfile.TemporaryDirectory(dir=self.logs) as out, mock.patch.object(run, "run") as cmd:
                def detect(*args, **kwargs):
                    if args[0].endswith("detect-package-gates.sh"):
                        subprocess.run(args, check=True, capture_output=True, **kwargs)
                cmd.side_effect = detect
                run.package(cell, Path(out))
                cmd.assert_any_call("go", "mod", "verify")
                cmd.assert_called_with("make", "ci-" + cell)


if __name__ == "__main__":
    unittest.main(verbosity=2)
