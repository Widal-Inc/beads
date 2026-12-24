"""Render the installed native observation from the pinned legacy and PR workflows."""
import copy
import json
from pathlib import Path

import yaml

import coverage_review as review
from identity import HERE, WINDOWS, digest, require

LINUX = ("test", "pure", "release-cross", "embedded", "integration", "doltserver",
         "proxied", "server-storage", "cmd-dolt", "package-mcp", "package-npm")
WORKERS = (*LINUX, WINDOWS, *review.WINDOWS)
DRIVER = ".github/hosted-trial/native.py"
# A partial rerun can reuse a successful preflight from the first attempt.
FIRST = "github.run_number == '1' && github.run_attempt == '1' && github.triggering_actor == github.actor"
READY = FIRST + " && needs.preflight.result == 'success' && needs.preflight.outputs.pin != ''"


def windows_steps(name, job):
    # Reuse native commands from the pinned PR workflow. Resolve its Windows
    # matrix row here so every required result has its own fixed identifier.
    keys = iter({
        "test-windows-liveness": ["liveness"],
        "test-windows-small": ["doltversion", "dbproxy-server"],
        "worktree-remove-windows": ["worktree-remove"],
        "check-doc-freshness-platforms": ["doc-freshness", "text-eol"],
        "pr-preflight-platforms": ["preflight", "prebuilt", "hook-and-fallback", "benchmark-env"],
        "windows-make-shell": [],
    }[name])
    for step in job["steps"][1:]:
        action = step.get("uses", "")
        if action.startswith("actions/cache/") or step.get("id") in ("toolchain-keys", "cygwin-cached"):
            continue
        condition = step.pop("if", "")
        if condition in ("matrix.os == 'macos-latest'", "${{ !cancelled() && steps.cygwin.outcome == 'failure' }}"):
            continue
        if action.startswith("actions/setup-go@"):
            step["with"].update(cache=False, token="")
        if step.get("id") == "install-msys2":
            step["env"]["MSYS2_PACKAGE_CACHE_HIT"] = "false"
        if step.get("id") == "cygwin":
            # No soft failure, fallback or warning-only branch.
            require(step.pop("continue-on-error") is True, "Cygwin policy drift")
        if step.get("id") == "cygwin-test":
            step["env"]["CYGWIN_ROOT"] = "${{ steps.cygwin.outputs.root }}"
        if "run" in step:
            command = step["run"].replace("${{ matrix.expected_goos }}", "windows")
            if command.startswith("go test "):
                key = next(keys)
                step.setdefault("id", key)
                # Keep the original selector and argument quoting. Only add
                # JSON output to check native passes, including zero matches.
                command = f"python {DRIVER} go {key} " + command[len("go test "):]
            step["run"] = command
        yield step
    require(next(keys, None) is None, name)


def seal(steps):
    # Check actual outcomes inside each worker. Use neither artifacts nor
    # step output supplied by a test process as the aggregate job result.
    for i, step in enumerate(steps):
        step.setdefault("id", f"step{i}")
    return {"name": "Require every step", "shell": "python",
            "env": {"OUTCOMES": " ".join("${{ steps." + step["id"] + ".outcome }}" for step in steps)},
            "run": f'import os\nif os.environ["OUTCOMES"].split(" ") != ["success"] * {len(steps)}:\n'
                   '    raise SystemExit("Incomplete native execution")\n'}


def render():
    template = HERE / "workflow.yml"
    pr = Path(".github/workflows/pr.yml")
    require(digest(template) == review.TRIAL and digest(pr) == review.PR, "review command drift")
    trial = yaml.safe_load(template.read_bytes())
    upstream = yaml.safe_load(pr.read_bytes())["jobs"]
    jobs = trial["jobs"]
    preflight = jobs["preflight"]
    trigger = trial[True]
    trigger["pull_request"]["types"] = ["ready_for_review"]
    eligibility = (
        FIRST + " && github.event.action == 'ready_for_review' && "
        "github.actor == github.event.sender.login && "
        "github.event.number == github.event.pull_request.number && "
        "github.event.pull_request.base.repo.private == false && "
        "github.event.pull_request.head.repo.private == false && "
        + preflight["if"].replace("HOSTED_TRIAL_PR_BASE_HEAD", "NATIVE_CI_PR_BASE_HEAD")
    )
    preflight["if"] = eligibility
    checkout, identity, probe = preflight["steps"]
    identity["run"] = f"python3 {DRIVER} check"
    preflight["steps"].append(seal(preflight["steps"]))
    result = {"preflight": preflight}
    artifact, = [s["uses"] for s in jobs["test"]["steps"] if s.get("id") == "package"]
    for name in WORKERS:
        windows = name not in LINUX
        python = "python" if windows else "python3"
        steps = [checkout, dict(identity, run=f"{python} {DRIVER} check")]
        if name in review.WINDOWS:
            source = upstream[name]
            steps.extend(windows_steps(name, source))
        else:
            source = jobs["cmd" if name == "embedded" else name]
            if not windows:
                steps.append(probe)
            for setup in source["steps"]:
                action = setup.get("uses", "")
                if action.startswith("actions/setup-") and (
                    ("setup-go@" in action and name in (WINDOWS, "test", "pure", "package-mcp", "package-npm"))
                    or ("setup-node@" in action and name in ("package-npm", "pure"))
                    or ("setup-python@" in action and name == "package-mcp")
                ):
                    setup = copy.deepcopy(setup)
                    setup.pop("if", None)
                    steps.append(setup)
            timeout = {30: 20, 90: 70, 240: 195, 330: 290}[source["timeout-minutes"]]
            step = {"id": "execute", "timeout-minutes": timeout, "run": f"{python} {DRIVER} execute"}
            if windows:
                step["env"] = {"CGO_ENABLED": "0"}
            steps.append(step)
            if name == "test":
                upload, = [s for s in source["steps"] if s.get("id") == "package"]
                upload.pop("if")
                upload["with"]["name"] = "native-bd-${{ github.run_id }}-${{ github.run_attempt }}"
                steps.append(upload)
        # Preserve diagnostic data even on a failed command. The result
        # still requires all commands and both evidence steps to succeed.
        for i, step in enumerate(steps):
            step.setdefault("id", f"step{i}")
        outcomes = {s["id"]: "${{ steps." + s["id"] + ".outcome }}" for s in steps}
        steps.append({"id": "report", "if": "${{ !cancelled() && steps.identity.outcome == 'success' }}",
                      "env": {"NATIVE_STEPS": json.dumps(outcomes)},
                      "run": f"{python} {DRIVER} report"})
        steps.append({"id": "evidence", "if": "${{ !cancelled() && steps.report.outcome == 'success' }}",
                      "uses": artifact,
                      "with": {"name": "native-cases-${{ github.run_id }}-${{ github.run_attempt }}-" + name,
                               "path": "${{ runner.temp }}/native-cases.json",
                               "retention-days": 1, "if-no-files-found": "error"}})
        steps.append(seal(steps))
        result[name] = {"needs": "preflight", "if": READY,
                        "runs-on": "windows-latest" if windows else "ubuntu-24.04",
                        "timeout-minutes": source["timeout-minutes"],
                        "env": {"PREFLIGHT_PIN": "${{ needs.preflight.outputs.pin }}"}, "steps": steps}

    required = ["preflight", *WORKERS]
    result["native-result"] = {
        "permissions": {}, "if": "always() && " + eligibility, "needs": required,
        "runs-on": "ubuntu-24.04", "timeout-minutes": 5,
        "steps": [{"env": {"RESULTS": "${{ toJSON(needs) }}"}, "shell": "python", "run": f"""\
import json, os, re
def unique(items):
    if len(dict(items)) != len(items):
        raise SystemExit("Duplicate field")
    return dict(items)
results = json.loads(os.environ["RESULTS"], object_pairs_hook=unique)
required = set("{' '.join(required)}".split())
if type(results) is not dict or results.keys() != required:
    raise SystemExit("Missing or unexpected native jobs")
for name in sorted(required):
    job = results[name]
    if (type(job) is not dict or set(job) != {{"result", "outputs"}} or job["result"] != "success"
            or type(job["outputs"]) is not dict or (name != "preflight" and job["outputs"])):
        raise SystemExit("Incomplete native job " + name)
pin = results["preflight"]["outputs"]
if set(pin) != {{"pin"}}:
    raise SystemExit("Missing preflight binding")
env = os.environ
number, base, head, merge, tree, workflow, revision, run, attempt, plan = pin["pin"].split(":")
if (env["OPT_IN"] != ":".join([number, base, head]) or merge != env["GITHUB_SHA"]
        or not re.fullmatch("[a-f0-9]{{40}}", tree) or revision != merge
        or workflow != env["GITHUB_WORKFLOW_REF"] or revision != env["GITHUB_WORKFLOW_SHA"]
        or env.get("GITHUB_RUN_NUMBER") != "1"
        or run != env["GITHUB_RUN_ID"] or attempt != env["GITHUB_RUN_ATTEMPT"] or attempt != "1"
        or plan != "{review.PLAN}"):
    raise SystemExit("Mixed or stale preflight")
print("Native jobs succeeded. Existing PR gates still apply.")
"""}]}
    for name, job in result.items():
        job["name"] = "Native observation / " + name
    return {"name": "Native coverage observation", "on": trigger,
            "permissions": trial["permissions"], "env": dict(trial["env"], OPT_IN="${{ vars.NATIVE_CI_PR_BASE_HEAD }}"),
            "jobs": result}


class Dumper(yaml.SafeDumper):
    pass


def string(dumper, value):
    return dumper.represent_scalar("tag:yaml.org,2002:str", value, style="|" if "\n" in value else None)


Dumper.add_representer(str, string)


def document():
    return yaml.dump(render(), Dumper=Dumper, sort_keys=False, width=4096)


if __name__ == "__main__":
    print(document(), end="")
