"""Grant user namespaces to two executables on a dedicated hosted fork worker."""
import argparse
import os
from pathlib import Path
import re
import subprocess

RESTRICTION = Path("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
HOSTED_JOB = {"RUNNER_ENVIRONMENT": "github-hosted", "RUNNER_OS": "Linux",
              "RUNNER_ARCH": "X64", "GITHUB_REPOSITORY_ID": "1478909940",
              "GITHUB_EVENT_NAME": "pull_request", "GITHUB_JOB": "fork-full"}


def profile(kind, executable):
    if kind == "unshare":
        valid = executable == "/usr/bin/unshare"
    elif kind == "linux-sandbox":
        # The checksum-verified Bazel binary extracts its own linux-sandbox.
        # Reject profile glob syntax and accept only its exact install path.
        valid = re.fullmatch(r"/[A-Za-z0-9_./-]+/install/[0-9a-f]+/linux-sandbox", executable)
    else:
        valid = False
    if not valid:
        raise ValueError("unexpected namespace executable")
    return ("abi <abi/4.0>,\ninclude <tunables/global>\n"
            f'profile beads-fork-{kind} "{executable}" flags=(unconfined) {{\n'
            "  userns,\n}\n")


def grant(kind, binary):
    if os.getuid() == 0 or any(os.environ.get(key) != value for key, value in HOSTED_JOB.items()):
        raise ValueError("namespace grant requires the dedicated non-root hosted fork job")
    executable = binary.resolve(strict=True)
    if not executable.is_file() or not os.access(executable, os.X_OK):
        raise ValueError("namespace executable is missing or not executable")
    policy = profile(kind, str(executable))
    restriction = RESTRICTION.read_text().strip()
    if restriction == "1":
        # Add only this attachment, without replacing existing profiles or
        # changing a sysctl. The dedicated job VM is discarded after the run.
        subprocess.run(["sudo", "-n", "/usr/sbin/apparmor_parser", "--add", "--skip-cache"],
                       input=policy, text=True, check=True)
        print("Installed executable-scoped userns profile:", executable, flush=True)
    elif restriction != "0":
        raise ValueError("unexpected AppArmor userns restriction")
    if RESTRICTION.read_text().strip() != restriction:
        raise ValueError("AppArmor userns restriction changed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("kind", choices=("unshare", "linux-sandbox"))
    parser.add_argument("binary", type=Path)
    args = parser.parse_args()
    grant(args.kind, args.binary)
