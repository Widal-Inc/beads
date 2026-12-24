"""Verify a configured inventory and one fresh Bazel invocation at a time."""
import json
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET

from identity import HERE, digest, require

sys.path.insert(0, "tools/bazel")
from equivalence import testlog_xmls

PLAN = json.loads((HERE / "plan.json").read_text())
EMBEDDED = ("cmd", "store", "http", "backend")
CONFIG = {"test": "ci", "embedded": "embedded", "integration": "integration", "doltserver": "doltserver",
          "proxied": "doltserver-proxied", "server-storage": "doltserver-integration",
          "cmd-dolt": "doltserver-cmd", **dict.fromkeys(EMBEDDED, "embedded")}
REPLAY_TARGET = "//internal/storage/schema:schema_test"
REPLAY_CASE = "TestIgnoredWispReplay"
MANAGED = "//cmd/bd:bd_managed_local_test"
PURE = "//cmd/bd:bd_test"
# Integration-tagged tests that need a Dolt server this lane cannot start: the
# hosted lanes have no container runtime, and the lane skips Dolt tests
# (BEADS_TEST_SKIP=dolt). Their test target may therefore list only skipped
# tests there. The exemption is exact: the label and its whole set of top-level
# tests must match, so a renamed, added or failing test still fails the lane.
NEEDS_DOLT_CONTAINER = {
    "//internal/testutil/fixtures:fixtures_test":
        {"TestLargeDolt", "TestXLargeDolt", "TestLargeFromJSONL"},
}
START = {"//internal/storage/embeddeddolt:embeddeddolt_test": 1,
         "//internal/tracker:tracker_test": 1}


def targets(cell):
    if cell == "embedded":
        return {label: n for part in EMBEDDED for label, n in PLAN[part].items()}
    return PLAN[cell]


def configured(cell, rows):
    # Independently apply the committed test filters to configured rules.
    config = CONFIG[cell] if cell != "test" else "prcore"
    filters, = re.findall(rf"^test:{config} --test_tag_filters=(\S+)$",
                          Path(".bazelrc").read_text(), re.M)
    include = {tag for tag in filters.split(",") if not tag.startswith("-")}
    exclude = {"manual"} | {tag[1:] for tag in filters.split(",") if tag.startswith("-")}
    actual = {}
    for label, count, tags in rows:
        label = re.sub(r"^@{1,2}(?:_main)?(?=//)", "", label)
        tags = set(tags)
        if exclude & tags or (include and not include & tags):
            continue
        require(label not in actual, f"duplicate configuration {label}")
        actual[label] = max(1, count)
    if cell == "integration":
        require(actual.pop(PURE) == 16, "integration exclusion drift")
    cells = EMBEDDED if CONFIG[cell] == "embedded" else (cell,)
    expected = {k: n for key in cells for k, n in PLAN[key].items()}
    require(sum(len(PLAN[key]) for key in cells) == len(expected), "overlapping partitions")
    require(actual and actual == expected, f"configured graph drift {actual.items() ^ expected.items()}")


def configured_rows(raw, labels):
    rows = []
    seen = set()
    for result in json.loads(raw)["results"]:
        target = result["target"]
        rule = target["rule"]
        label = rule["name"]
        require(target["type"] == "RULE" and rule["ruleClass"].endswith("_test") and
                label in labels and label not in seen, f"unexpected configured test {label}")
        seen.add(label)
        attrs = {attr["name"]: attr for attr in rule["attribute"]}
        require(len(attrs) == len(rule["attribute"]), f"duplicate attributes {label}")
        shards, tags = attrs["shard_count"], attrs["tags"]
        count, values = shards["intValue"], tags.get("stringListValue", [])
        require(shards["type"] == "INTEGER" and type(count) is int and count >= -1 and
                tags["type"] == "STRING_LIST" and isinstance(values, list) and
                "selectorList" not in shards and "selectorList" not in tags and
                all(isinstance(tag, str) for tag in values), f"invalid test attributes {label}")
        rows.append((label, count, values))
    require(seen == labels, f"configured test inventory drift {seen ^ labels}")
    return rows


def check_graph(cell, out):
    # Discover all workspace test rules before analysis. A wildcard cquery
    # also configures unrelated non-test rules (including release_cross).
    discovery = subprocess.check_output(
        ["bazel", "query", 'kind(".*_test rule", //...)', "--output=label"], text=True)
    (out / "test-labels.txt").write_text(discovery)
    labels = discovery.splitlines()
    require(labels and len(labels) == len(set(labels)) and all(label.startswith("//") for label in labels),
            "invalid discovered test inventory")
    # Bazel 9's JSON proto formatter exposes configured attributes, including
    # defaults and resolved selects, without relying on Starlark provider fields.
    # Select the target configuration: some test rules also occur as
    # dependencies in a different configuration (e.g. pure Go).
    args = ["bazel", "cquery", "config(set(" + " ".join(labels) + "), target)",
            "--universe_scope=" + ",".join(labels), "--@rules_go//go/config:race",
            "--output=jsonproto", "--proto:output_rule_attrs=shard_count,tags",
            "--noproto:rule_inputs_and_outputs"]
    if cell in ("integration", "server-storage", "cmd-dolt"):
        args.append("--config=" + CONFIG[cell])
    raw = subprocess.check_output(args, text=True)
    (out / "configured.json").write_text(raw)
    configured(cell, configured_rows(raw, set(labels)))


def managed_names(shard):
    names = []
    for line in Path("cmd/bd/managed_local_shards.txt").read_text().splitlines():
        fields = line.partition("#")[0].split()
        if fields:
            n, name = fields
            require(1 <= int(n) <= PLAN["proxied"][MANAGED], "managed shard")
            if int(n) == shard:
                names.append(name)
    require(names and len(names) == len(set(names)), "empty/duplicate managed manifest")
    return names


def pure_pattern():
    pattern, = re.findall(r"^ +PURE_CMD_BD_TESTS: '([^']+)'",
                          Path(".github/workflows/bazel.yml").read_text(), re.M)
    require(re.fullmatch(r"\^Test\(\w+(?:\|\w+)+\)", pattern), "unsupported pure selector")
    return pattern


def xml_check(path, cell, label, shard, kind):
    root = ET.parse(path).getroot()
    require(root.tag in ("testsuites", "testsuite") and
            not any(t.tag in ("failure", "error") for t in root.iter()), path)
    for suite in root.iter("testsuite"):
        require(all(int(suite.get(key, "0")) == 0 for key in ("errors", "failures")), path)
    top = [tc for tc in root.iter("testcase") if re.fullmatch(r"Test\w+", tc.get("name", ""))]
    passed = [tc.get("name") for tc in top if tc.find("skipped") is None]
    if cell == "replay":
        case, = root.iter("testcase")
        require(root.find(".//skipped") is None and kind == "go_test rule" and passed == [REPLAY_CASE] and
                case.get("status", "run") == "run" and case.get("result", "completed") == "completed" and
                all(s.get("skipped", "0") == "0" for s in root.iter("testsuite")), path)
        log = path.with_name("test.log").read_text()
        require(re.findall(r"^=== RUN   (.+)$", log, re.M) == [REPLAY_CASE] and
                re.findall(r"^--- PASS: (\S+) \([0-9.]+s\)$", log, re.M) == [REPLAY_CASE] and
                not re.search(r"--- (SKIP|FAIL):|no tests to run", log), "replay log")
    if cell == "startup":
        require(not top, "unexpected startup tests")
    elif kind == "go_test rule" or cell != "test":
        exempt = cell == "integration" and (label.startswith("//scripts/repochecks:")
                                           or label == "//tools/bazel:dolt_version_test"
                                           or {tc.get("name") for tc in top} == NEEDS_DOLT_CONTAINER.get(label))
        require(exempt or passed, f"no passing Go test in {path}")
    if label == MANAGED:
        require(sorted(passed) == sorted(managed_names(shard)) and len(top) == len(passed),
                f"managed-local selection drift {path}")
    if cell == "pure":
        pattern = pure_pattern()
        require(all(re.match(pattern, tc.get("name")) for tc in top), "wrong pure selection")
        require(all(any(name.startswith("Test" + prefix) for name in passed)
                    for prefix in pattern.removeprefix("^Test(").removesuffix(")").split("|")),
                "missing pure test family")


def verify(cell, bep, logs, invocation):
    plan = {"startup": START, "pure": {PURE: 1}, "replay": {REPLAY_TARGET: 1}}.get(cell) or targets(cell)
    require(plan, "empty plan")
    want = {(label, i) for label, n in plan.items() for i in range(1, n + 1)}
    kinds, summaries, results, configs = {}, set(), {}, {}
    starts, finishes, completed = [], [], {}
    with bep.open() as stream:
        for line in stream:
            event = json.loads(line)
            key = event["id"]
            require("aborted" not in event, "aborted event")
            if "started" in key:
                start = event["started"]
                starts.append((start["uuid"], start["command"], start["buildToolVersion"]))
            if "buildFinished" in key:
                code = event["finished"]["exitCode"]
                finishes.append((code["name"], code.get("code", 0)))
            if "targetConfigured" in key:
                label = key["targetConfigured"]["label"]
                if label in plan and not key["targetConfigured"].get("aspect"):
                    kind = event["configured"]["targetKind"]
                    require(kind in ("sh_test rule", "go_test rule") and label not in kinds, label)
                    kinds[label] = kind
            if "targetCompleted" in key:
                target = key["targetCompleted"]
                label = target["label"]
                if label in plan and not target.get("aspect"):
                    require(event["completed"]["success"] is True and label not in completed,
                            f"target completion {label}")
                    completed[label] = target["configuration"]["id"]
            if "testSummary" not in key and "testResult" not in key:
                continue
            target = key.get("testSummary") or key["testResult"]
            label, config = target["label"], target["configuration"]["id"]
            require(label in plan and re.fullmatch("[a-f0-9]{64}", config)
                    and configs.setdefault(label, config) == config, f"unexpected {target}")
            if "testSummary" in key:
                summary = event["testSummary"]
                require(label not in summaries and summary["overallStatus"] == "PASSED" and
                        summary.get("shardCount", 0) == (plan[label] if plan[label] > 1 else 0)
                        and summary["attemptCount"] == 1 and summary.get("totalNumCached", 0) == 0,
                        f"summary {label}")
                summaries.add(label)
                continue
            pair = (label, target["shard"])
            body = event["testResult"]
            info = body["executionInfo"]
            require(pair in want and pair not in results and target["run"] == target["attempt"] == 1
                    and body["status"] == "PASSED" and not body.get("cachedLocally")
                    and not info.get("cachedRemotely") and info["strategy"] == "linux-sandbox",
                    f"invalid execution {target}")
            path = Path(testlog_xmls(str(logs), label, plan[label])[pair[1] - 1])
            for output in ([path, path.with_name("test.log")] if cell == "replay" else [path]):
                uri, = [urlparse(f["uri"]) for f in body["testActionOutput"] if f["name"] == output.name]
                require(uri.scheme == "file" and not uri.netloc and
                        Path(unquote(uri.path)).resolve(strict=True) == output.resolve(strict=True), output)
            results[pair] = path
    require(starts == [(invocation, "test", "9.3.1")] and finishes == [("SUCCESS", 0)],
            "wrong or incomplete invocation")
    require(completed == configs, "configured target/result mismatch")
    require(results.keys() == want and kinds.keys() == summaries == plan.keys(), "incomplete coverage")
    for (label, shard), path in sorted(results.items()):
        xml_check(path, cell, label, shard, kinds[label])
        print(label, shard, configs[label], digest(path))
    print(cell, invocation, len(results), "fresh executions", digest(bep))
