"""Diagnostic case inventory. Never consume these files as proof of success."""
import hashlib
import json
import os
from pathlib import Path
import re
import xml.etree.ElementTree as ET

from identity import WINDOWS, digest, require
import verify

TEST = re.compile(r"Test[A-Za-z0-9_]{1,200}")


def case(name, status):
    # Dynamic subtest names can contain paths or arguments. Keep the Go
    # identifier and a reproducible fingerprint of the full case name.
    top = name.partition("/")[0]
    return {"test": top if TEST.fullmatch(top) else None,
            "sha256": hashlib.sha256(name.encode()).hexdigest(), "status": status}


def record(key, text):
    rows = []
    if key == "wasm-hook":
        for status, name in re.findall(r"^\s*--- (PASS|FAIL|SKIP): (\S+)", text, re.M):
            rows.append(case(name, status.lower()))
    else:
        for line in text.splitlines():
            event = json.loads(line)
            if event.get("Test") and event["Action"] in ("pass", "fail", "skip"):
                rows.append(case(event["Test"], event["Action"]))
    with (Path(os.environ["RUNNER_TEMP"]) / f"cases-{key}.json").open("x") as output:
        json.dump(rows, output)


def xml_case(node):
    if node.find("error") is not None or node.find("failure") is not None:
        status = "fail"
    elif node.find("skipped") is not None or node.get("status") == "notrun":
        status = "skip"
    elif node.get("status", "run") != "run" or node.get("result", "completed") != "completed":
        status = "unknown"
    else:
        status = "pass"
    return case(node.get("name", ""), status)


def plans(job):
    if job in verify.CONFIG:
        yield job, verify.targets(job)
    if job == "doltserver":
        yield "replay", {verify.REPLAY_TARGET: 1}
    if job == "pure":
        yield "startup", verify.START
        yield "pure", {verify.PURE: 1}


def inventory(job, logs, temp):
    # Walk only the fixed plan. Never take paths from BEP events or publish
    # arbitrary XML attributes, skip messages, stdout, logs or traces.
    for cell, plan in plans(job):
        bep = temp / "hosted" / f"{cell}.bep"
        data = {"cell": cell, "bep_sha256": digest(bep) if bep.is_file() else None, "shards": []}
        for label, count in sorted(plan.items()):
            for shard, name in enumerate(verify.testlog_xmls(str(logs), label, count), 1):
                row = {"label": label, "shard": shard}
                data["shards"].append(row)
                try:
                    xml = Path(name).read_bytes()
                    row["xml_sha256"] = hashlib.sha256(xml).hexdigest()
                    row["cases"] = [xml_case(c) for c in ET.fromstring(xml).iter("testcase")]
                except (OSError, ET.ParseError):
                    row["cases"] = None
        yield data


def report(job, commands):
    temp = Path(os.environ["RUNNER_TEMP"])
    steps = json.loads(os.environ["NATIVE_STEPS"])
    require(steps and all(v in ("success", "failure", "skipped", "cancelled") for v in steps.values()),
            "invalid step outcomes")
    keys = steps.keys() & commands.keys()
    if job in (WINDOWS, "pure"):
        keys.add("drive-path" if job == WINDOWS else "wasm-hook")
    direct = {}
    for key in keys:
        path = temp / f"cases-{key}.json"
        if not path.is_file():
            direct[key] = None
            continue
        rows = json.loads(path.read_bytes())
        for row in rows:
            require(row.keys() == {"test", "sha256", "status"} and
                    (row["test"] is None or TEST.fullmatch(row["test"])) and
                    re.fullmatch("[a-f0-9]{64}", row["sha256"]) and
                    row["status"] in ("pass", "fail", "skip"), "invalid case record")
        direct[key] = rows
    data = {"job": job, "pin": os.environ["PREFLIGHT_PIN"], "steps": steps,
            "direct": direct, "bazel": list(inventory(job, Path("bazel-testlogs"), temp))}
    # A failed worker can still contribute partial evidence. On a green
    # worker, reject missing records even if an earlier step verified them.
    if all(v == "success" for v in steps.values()):
        require(all(direct.values()), "missing direct cases")
        for cell in data["bazel"]:
            require(cell["bep_sha256"] and all(row["cases"] is not None for row in cell["shards"]),
                    "missing Bazel evidence")
    with (temp / "native-cases.json").open("x") as output:
        json.dump(data, output, sort_keys=True)
