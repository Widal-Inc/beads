"""Offline controls for the downstream full qualification and real gate."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

import yaml

import full
import ownership
import userns

FLOW = yaml.safe_load(Path(".github/workflows/pr.yml").read_text())
JOB = FLOW["jobs"]["fork-full"]
GATE = FLOW["jobs"]["ci-gate"]["steps"][1]
OMITTED = {"BAZEL_EMBEDDED", "BAZEL_INTEGRATION", "BAZEL_PROXIED",
           "BAZEL_SERVER_STORAGE", "BAZEL_CMD_DOLT"}


class ForkCoverage(unittest.TestCase):
    def test_docs_release_pin_uses_canonical_source(self):
        self.check_docs_release_pin()

    def test_docs_release_pin_ignores_caller_git_environment(self):
        with tempfile.TemporaryDirectory() as tmp:
            decoy = Path(tmp) / "decoy"
            decoy.mkdir()
            env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
            env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)

            def git(*args):
                return subprocess.check_output(["git", "-C", str(decoy), *args], env=env,
                                               text=True, stderr=subprocess.PIPE).strip()

            git("init", "-b", "decoy")
            git("config", "user.name", "Decoy")
            git("config", "user.email", "decoy@example.invalid")
            (decoy / "tracked").write_text("decoy\n")
            git("add", "tracked")
            git("commit", "-m", "decoy")
            git("tag", "decoy-tag")
            git_dir = decoy / ".git"

            def snapshot():
                return {
                    "refs": git("show-ref"),
                    "HEAD": (git_dir / "HEAD").read_bytes(),
                    "config": (git_dir / "config").read_bytes(),
                    "index": (git_dir / "index").read_bytes(),
                    "tracked": (decoy / "tracked").read_bytes(),
                }

            before = snapshot()
            hostile_env = dict(GIT_DIR=str(git_dir), GIT_WORK_TREE=str(decoy),
                               GIT_INDEX_FILE=str(git_dir / "index"), GIT_CONFIG_COUNT="1",
                               GIT_CONFIG_KEY_0="core.bare", GIT_CONFIG_VALUE_0="true")
            try:
                with mock.patch.dict(os.environ, hostile_env):
                    self.check_docs_release_pin()
            finally:
                self.assertEqual(snapshot(), before)

    def check_docs_release_pin(self):
        validate = next(step for step in FLOW["jobs"]["check-doc-flags"]["steps"]
                        if step.get("name") == "Validate docs against CLI")
        self.assertEqual(validate["run"], "./scripts/check-doc-flags.sh ./bd")
        resolver = Path("scripts/resolve-docs-bd.sh").resolve()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
            env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
                       GIT_ALLOW_PROTOCOL="file", TMPDIR=tmp, GITHUB_REPOSITORY_ID="")

            def git(repo, *args):
                return subprocess.check_output(["git", "-C", str(repo), *args], env=env,
                                               text=True, stderr=subprocess.PIPE).strip()

            upstream = root / "upstream"
            upstream.mkdir()
            git(upstream, "init", "-b", "main")
            git(upstream, "config", "user.name", "Fixture")
            git(upstream, "config", "user.email", "fixture@example.invalid")
            git(upstream, "commit", "--allow-empty", "-m", "release")
            git(upstream, "tag", "-a", "v1.4.0", "-m", "release")
            git(upstream, "tag", "unrelated")
            tag = git(upstream, "rev-parse", "refs/tags/v1.4.0")
            commit = git(upstream, "rev-parse", "HEAD")
            git(upstream, "commit", "--allow-empty", "-m", "fork base")
            fork = root / "fork"
            git(root, "clone", "--no-tags", upstream.as_uri(), str(fork))

            # Only the compiler is stubbed. Real Git fetches tags and checks
            # out the release, and the stand-in binary records that commit.
            bin_dir = root / "bin"
            bin_dir.mkdir()
            go = bin_dir / "go"
            go.write_text('#!/bin/bash\nset -eu\n'
                          '[[ "$CGO_ENABLED" == 0 && "$*" == "build -tags gms_pure_go -o $5 ./cmd/bd/" ]]\n'
                          'git rev-parse HEAD > "$5"\nchmod +x "$5"\n')
            go.chmod(0o755)
            env["PATH"] = str(bin_dir) + os.pathsep + env["PATH"]

            def resolve(name, origin, canonical=None, local_tag=False, conflict=False, succeeds=True):
                checkout = root / name
                git(root, "clone", "--no-tags", origin.as_uri(), str(checkout))
                (checkout / "scripts").mkdir()
                shutil.copy2(resolver, checkout / "scripts/resolve-docs-bd.sh")
                (checkout / "docs").mkdir()
                (checkout / "docs/cli-docs.pin").write_text("# release\nv1.4.0\n")
                if canonical:
                    git(checkout, "config", f"url.{canonical.as_uri()}.insteadOf", "https://github.com/gastownhall/beads.git")
                if local_tag:
                    git(checkout, "fetch", "--no-tags", upstream.as_uri(), "refs/tags/v1.4.0:refs/tags/v1.4.0")
                if conflict:
                    git(checkout, "tag", "v1.4.0")
                    conflicting_tag = git(checkout, "rev-parse", "refs/tags/v1.4.0")
                result = subprocess.run(["bash", str(checkout / "scripts/resolve-docs-bd.sh")],
                                        env=dict(env, GITHUB_REPOSITORY_ID=str(full.REPO_ID) if canonical else ""),
                                        text=True, capture_output=True)
                self.assertEqual(result.returncode == 0, succeeds, result.stdout + result.stderr)
                binary = checkout / "build/docs-bd/v1.4.0/bd"
                if succeeds:
                    self.assertEqual(Path(result.stdout.strip()), binary)
                    self.assertEqual(binary.read_text().strip(), commit)
                    self.assertEqual(git(checkout, "rev-parse", "refs/tags/v1.4.0"), tag)
                    if canonical:
                        self.assertEqual(git(checkout, "tag", "--list"), "v1.4.0")
                        self.assertEqual(git(checkout, "rev-parse", "--is-shallow-repository"), "false")
                else:
                    self.assertEqual(result.stdout, "")
                    self.assertFalse(binary.exists())
                    if conflict:
                        self.assertEqual(git(checkout, "rev-parse", "refs/tags/v1.4.0"), conflicting_tag)

            resolve("old-fork", fork, succeeds=False)
            resolve("fixed-fork", fork, upstream)
            resolve("upstream-checkout", upstream)
            resolve("local-tag", fork, local_tag=True)
            resolve("missing-canonical-tag", upstream, fork, succeeds=False)
            resolve("conflicting-tag", fork, upstream, conflict=True, succeeds=False)

    def test_graph(self):
        self.assertEqual(JOB["strategy"], {"fail-fast": False, "matrix": {"target": list(full.CELLS)}})
        self.assertEqual(len(set(full.CELLS)), 9)
        self.assertFalse(JOB["strategy"]["fail-fast"])
        self.assertNotIn("continue-on-error", JOB)
        self.assertEqual(JOB["permissions"], {"contents": "read"})
        self.assertEqual(JOB["runs-on"], "ubuntu-24.04")
        self.assertEqual(JOB["steps"][0]["with"], {
            "persist-credentials": False, "ref": "${{ github.sha }}", "fetch-depth": 2})
        self.assertEqual(JOB["steps"][2]["name"], "Run the fork CI harness tests")
        self.assertIn("render_native.py", JOB["steps"][2]["run"])
        for harness_test in ("fork-ci/test_full.py", "hosted-trial/test_native.py",
                             "hosted-trial/test_native_selection.py", "hosted-trial/test_trial.py",
                             "hosted-trial/test_coverage_review.py"):
            self.assertIn(f".github/{harness_test}", JOB["steps"][2]["run"])
        self.assertEqual(JOB["steps"][3]["run"], "bash .github/hosted-trial/setup.sh --fork-full")
        self.assertIn("fork-full", FLOW["jobs"]["ci-gate"]["needs"])
        self.assertEqual(GATE["env"]["FORK_FULL"], "${{ needs.fork-full.result }}")
        self.assertEqual(len(JOB["steps"]), 7)
        self.assertTrue(all("if" not in step and "continue-on-error" not in step for step in JOB["steps"][:6]))
        diagnostic = JOB["steps"][6]
        self.assertEqual(diagnostic["if"], "${{ failure() }}")
        self.assertNotIn("continue-on-error", diagnostic)
        self.assertEqual(diagnostic["uses"], JOB["steps"][5]["uses"])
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

    def test_private_root_only_for_ca_lanes(self):
        with mock.patch.object(full, "run") as run, mock.patch.object(full, "execute") as execute:
            for cell in full.CELLS:
                run.reset_mock()
                execute.reset_mock()
                full.qualify(cell)
                if cell in ("http", "backend", "integration", "cmd-dolt"):
                    self.assertEqual(run.call_args_list, [mock.call("bazel", "shutdown"),
                        mock.call("bash", ".github/fork-ci/private-root.sh", cell)])
                    execute.assert_not_called()
                else:
                    run.assert_not_called()
                    execute.assert_called_once_with(cell)

    def test_private_root_proves_identity_and_network_before_lane(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.dict(os.environ, RUNNER_TEMP=tmp):
            trial = Path(tmp) / "hosted"
            trial.mkdir()
            with mock.patch.object(full, "root_identity") as identity, \
                 mock.patch.object(full, "capture", return_value="/pinned/install/abcd"), \
                 mock.patch.object(full, "run") as run, mock.patch.object(full, "execute") as execute:
                identity.side_effect = ValueError("bad root")
                with self.assertRaisesRegex(ValueError, "bad root"):
                    full.execute_private_root("http", 1001, 1001, [1001, 27])
                run.assert_not_called()
                execute.assert_not_called()
                identity.side_effect = None
                run.side_effect = subprocess.CalledProcessError(1, "linux-sandbox")
                with self.assertRaises(subprocess.CalledProcessError):
                    full.execute_private_root("integration", 1001, 1001, [1001, 27])
                execute.assert_not_called()
                run.side_effect = None
                full.execute_private_root("http", 1001, 1001, [1001, 27])
                args = run.call_args_list[-2].args
                self.assertEqual(args[:3], ("/pinned/install/abcd/linux-sandbox", "-N", "-M"))
                self.assertEqual(args[4:11], ("-m", "/tmp", "-w", "/tmp", "--", "python3", "-B"))
                self.assertEqual(args[-3:], (str(trial / "probe"), "1001", "1001"))
                identity.assert_called_with(1001, 1001, [1001, 27])
                execute.assert_called_once_with("http")
                self.assertEqual(run.call_args, mock.call("bazel", "shutdown"))

    def test_ownership_probe_rejects_wrong_owner_and_unsafe_modes(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            uid = directory.stat().st_uid
            ownership.owned_directory(directory, uid)
            with self.assertRaisesRegex(ValueError, "untrusted fixture ancestor"):
                ownership.owned_directory(directory, uid + 1)
            directory.chmod(0o770)
            with self.assertRaisesRegex(ValueError, "untrusted fixture ancestor"):
                ownership.owned_directory(directory, uid)
            directory.chmod(0o707)
            with self.assertRaisesRegex(ValueError, "untrusted fixture ancestor"):
                ownership.owned_directory(directory, uid)
            directory.chmod(0o700)
            link = directory / "link"
            link.symlink_to(directory)
            with self.assertRaisesRegex(ValueError, "untrusted fixture ancestor"):
                ownership.owned_directory(link, uid)
            ca = directory / "ca.pem"
            ca.touch(mode=0o600)
            ownership.owned_file(ca, uid)
            for path, owner in ((ca, uid + 1), (directory, uid), (link, uid)):
                with self.assertRaisesRegex(ValueError, "untrusted CA file"):
                    ownership.owned_file(path, owner)
            ca.chmod(0o620)
            with self.assertRaisesRegex(ValueError, "untrusted CA file"):
                ownership.owned_file(ca, uid)
        with self.assertRaisesRegex(ValueError, "non-root"):
            ownership.root_identity(0, 0)
        # The shell must refuse a non-hosted invocation before sudo or mkdir.
        env = dict(os.environ, RUNNER_ENVIRONMENT="self-hosted")
        result = subprocess.run(["bash", ".github/fork-ci/private-root.sh", "http"], env=env)
        self.assertNotEqual(result.returncode, 0)

    def test_private_root_worker_ids_and_capabilities(self):
        with mock.patch.object(ownership.os, "getresuid", return_value=(1001,) * 3) as uid, \
             mock.patch.object(ownership.os, "getresgid", return_value=(1002,) * 3) as gid, \
             mock.patch.object(ownership.os, "getgroups", return_value=[27, 1002]), \
             mock.patch.object(ownership.Path, "read_text") as status:
            fields = {"CapPrm": 0, "CapEff": 0, "CapAmb": 0}
            status.side_effect = lambda: "\n".join(f"{key}: {value:016x}" for key, value in fields.items())
            ownership.worker_identity(1001, 1002, [1002, 27])
            for field in fields:
                fields[field] = 1
                with self.assertRaisesRegex(ValueError, field):
                    ownership.worker_identity(1001, 1002, [1002, 27])
                fields[field] = 0
            with self.assertRaisesRegex(ValueError, "supplementary"):
                ownership.worker_identity(1001, 1002, [1002])
            uid.return_value = (1001, 1001, 0)
            with self.assertRaisesRegex(ValueError, "saved"):
                ownership.worker_identity(1001, 1002)
            uid.return_value = (1001,) * 3
            gid.return_value = (1002, 1002, 0)
            with self.assertRaisesRegex(ValueError, "saved"):
                ownership.worker_identity(1001, 1002)

    def test_private_root_worker_environment_after_identity(self):
        values = ["PATH=/pinned/bin:/usr/bin", "GITHUB_WORKSPACE=/worker"]
        with mock.patch.object(ownership, "root_identity") as identity, \
             mock.patch.object(ownership.os, "chdir") as chdir, \
             mock.patch.object(ownership.os, "execvpe") as execute:
            identity.side_effect = ValueError("capability leak")
            with self.assertRaisesRegex(ValueError, "capability leak"):
                ownership.enter_worker("http", "1001", "1002", "27,1002", values)
            execute.assert_not_called()
            chdir.assert_not_called()
            identity.side_effect = None
            ownership.enter_worker("http", "1001", "1002", "27,1002", values)
            identity.assert_called_with(1001, 1002, [27, 1002])
            chdir.assert_called_once_with("/worker")
            execute.assert_called_once_with("python3",
                ["python3", "-B", ".github/fork-ci/full.py", "execute-private-root", "http", "1001", "1002", "27,1002"],
                {"PATH": "/pinned/bin:/usr/bin", "GITHUB_WORKSPACE": "/worker"})

    def test_private_root_gives_the_worker_only_the_ca_bundle(self):
        # Without root a file can still go to another group of this user. Use
        # one, where there is one, to see which paths of the copy change.
        group = next((gid for gid in os.getgroups() if gid != os.getgid()), None)
        if group is None:
            self.skipTest("the user has only one group, so a group comparison would prove nothing")
        bundle = Path("ssl/certs/ca-certificates.crt")
        with tempfile.TemporaryDirectory() as tmp:
            etc, copy = Path(tmp) / "etc", Path(tmp) / "copy"
            (etc / "ssl/certs").mkdir(parents=True)
            (etc / "ssl/private").mkdir(mode=0o710)
            for name in (bundle, "ssl/certs/other.pem", "passwd"):
                (etc / name).write_text(str(name))
            (etc / "ssl/openssl.cnf").symlink_to("../passwd")

            def worker_etc(target):
                return subprocess.run(
                    ["bash", "-c", 'source .github/fork-ci/private-root.sh; worker_etc "$@"', "control",
                     str(etc), str(target), f"{os.getuid()}:{group}"], capture_output=True, text=True)

            before = {path.relative_to(etc): path.lstat() for path in (etc, *etc.rglob("*"))}
            result = worker_etc(copy)
            self.assertEqual(result.returncode, 0, result.stderr)
            after = {path.relative_to(copy): path.lstat() for path in (copy, *copy.rglob("*"))}
            self.assertEqual(after.keys(), before.keys())
            for name, info in before.items():
                changed = name in (bundle, *bundle.parents)
                self.assertEqual(after[name].st_gid, group if changed else info.st_gid, name)
                self.assertEqual(after[name].st_mode, info.st_mode, name)
                self.assertEqual((etc / name).lstat().st_ctime_ns, info.st_ctime_ns, name)
            # Without the bundle the lane must stop here, not in one test later.
            (etc / bundle).unlink()
            self.assertNotEqual(worker_etc(Path(tmp) / "second").returncode, 0)
            # A symbolic link where the copy needs a directory is refused,
            # since chown --no-dereference guards only the last component.
            (etc / bundle).write_text(str(bundle))
            (etc / "ssl/certs/other.pem").unlink()
            (etc / "ssl/certs").rename(etc / "ssl/real-certs")
            (etc / "ssl/certs").symlink_to("real-certs")
            self.assertNotEqual(worker_etc(Path(tmp) / "third").returncode, 0)

    def test_private_root_shell_validation(self):
        def control(code, *args, env=None):
            return subprocess.run(["bash", "-c", 'source .github/fork-ci/private-root.sh; ' + code,
                                   "control", *args], env=env, capture_output=True, text=True)

        # Real same-namespace and malformed namespace calls must fail before
        # the privileged stage allocates its path.
        self.assertNotEqual(control('private_namespace "$(readlink /proc/self/ns/mnt)"').returncode, 0)
        self.assertNotEqual(control("private_namespace invalid").returncode, 0)
        self.assertNotEqual(control("trusted_mount_parent /tmp").returncode, 0)
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            directory.chmod(0o777)
            self.assertNotEqual(control('trusted_mount_parent "$1"', tmp).returncode, 0)
            link = directory / "link"
            link.symlink_to("/run")
            self.assertNotEqual(control('trusted_mount_parent "$1"', str(link)).returncode, 0)
        if os.getuid() != 0:
            args = '"$$" "$(readlink /proc/$$/ns/mnt)" "$(id -u)" "$(id -g)"'
            self.assertEqual(control(f'caller_identity {args} "$(caller_groups "$$")"').returncode, 0)
            self.assertNotEqual(control(f'caller_identity {args} 0').returncode, 0)
        self.assertNotEqual(control('caller_identity "$$" "$(readlink /proc/$$/ns/mnt)" 0 0 ""').returncode, 0)

        necessary = dict(HOME="/home/runner", PATH="/pinned/bin:/usr/bin", RUNNER_TEMP="/worker/temp",
                         GITHUB_WORKSPACE="/worker/workspace", GITHUB_RUN_ID="1", GITHUB_RUN_ATTEMPT="2")
        env = dict(necessary, LD_PRELOAD="/bad", BASH_ENV="/bad", GITHUB_TOKEN="fake", PYTHONPATH="/bad")
        # Invoke the non-privileged control shell with no startup or loader
        # injection. Set suspect values only inside the shell before capture.
        result = control('export LD_PRELOAD=/bad BASH_ENV=/bad; worker_environment; '
                         'validate_worker_environment "${worker_env[@]}"; printf "%s\\n" "${worker_env[@]}"',
                         env={key: value for key, value in env.items() if key not in ("LD_PRELOAD", "BASH_ENV")})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(dict(line.split("=", 1) for line in result.stdout.splitlines()), necessary)
        valid = [f"{key}={value}" for key, value in necessary.items()]
        self.assertEqual(control('validate_worker_environment "$@"', *valid).returncode, 0)
        for invalid in ("BASH_ENV=/bad", "LD_PRELOAD=/bad", "PATH=/bad", "--help", "GITHUB_TOKEN=fake"):
            self.assertNotEqual(control('validate_worker_environment "$@"', *valid, invalid).returncode, 0)
        self.assertNotEqual(control('validate_worker_environment "$@"', *valid[:-1]).returncode, 0)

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
