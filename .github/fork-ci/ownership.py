"""Fail-closed proof of identity and CA fixture ancestry in the real sandbox."""
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "hosted-trial"))
from identity import require

SYSTEM_CA = Path("/etc/ssl/certs/ca-certificates.crt")


def owned_directory(path, uid):
    info = path.lstat()
    require(stat.S_ISDIR(info.st_mode) and info.st_uid == uid and
            not info.st_mode & 0o022, f"untrusted fixture ancestor: {path}")


def owned_file(path, uid):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_uid == uid and
            not info.st_mode & 0o022, f"untrusted CA file: {path}")


def worker_identity(uid, gid, groups=None):
    require(uid != 0 and os.getresuid() == (uid,) * 3,
            "expected real, effective and saved non-root UID")
    require(os.getresgid() == (gid,) * 3, "unexpected real, effective or saved GID")
    if groups is not None:
        require(sorted(os.getgroups()) == sorted(groups), "unexpected supplementary groups")
    fields = dict(line.split(":", 1) for line in Path("/proc/self/status").read_text().splitlines())
    for field in ("CapPrm", "CapEff", "CapAmb"):
        require(int(fields[field].strip(), 16) == 0, f"unexpected capabilities: {field}")


def root_identity(uid, gid, groups=None):
    worker_identity(uid, gid, groups)
    require(uid != int(Path("/proc/sys/kernel/overflowuid").read_text()), "unmapped worker UID")
    owned_directory(Path("/"), uid)
    require(Path("/").stat().st_gid == gid, "unexpected root group")
    require(os.statvfs("/").f_flag & os.ST_RDONLY, "private root must be read-only")


def sandbox_identity(uid, gid):
    root_identity(uid, gid)
    mapping = Path("/proc/self/uid_map").read_text().split()
    require(mapping == [str(uid), str(uid), "1"], "unexpected sandbox UID map")
    group_mapping = Path("/proc/self/gid_map").read_text().split()
    require(group_mapping == [str(gid), str(gid), "1"],
            "unexpected sandbox GID map")
    owned_directory(Path("/tmp"), uid)
    with tempfile.TemporaryDirectory(dir="/tmp") as scratch:
        directory = Path(scratch)
        owned_directory(directory, uid)
        ca = directory / "ca.pem"
        ca.touch(mode=0o600)
        info = ca.stat()
        require(info.st_uid == uid and stat.S_IMODE(info.st_mode) == 0o600,
                "unexpected real CA fixture ownership or mode")
    owned_file(SYSTEM_CA, uid)
    for directory in SYSTEM_CA.parents:
        owned_directory(directory, uid)
    require(Path("/etc/passwd").stat().st_uid != uid, "more of /etc than the CA bundle changed owner")
    print(f"Sandbox ownership verified: uid={uid}, uid_map={' '.join(mapping)}, "
          f"gid_map={' '.join(group_mapping)}, "
          f"root={Path('/').stat().st_uid}, tmp={Path('/tmp').stat().st_uid}, "
          f"system_ca={SYSTEM_CA.stat().st_uid}", flush=True)


def enter_worker(cell, uid, gid, groups, values):
    # setpriv launched this interpreter with a clean environment. Verify the
    # drop before activating the original worker's PATH or other variables.
    root_identity(int(uid), int(gid), [int(group) for group in groups.split(",")] if groups else [])
    env = dict(value.split("=", 1) for value in values)
    os.chdir(env["GITHUB_WORKSPACE"])
    os.execvpe("python3", ["python3", "-B", ".github/fork-ci/full.py", "execute-private-root",
                          cell, uid, gid, groups], env)


if __name__ == "__main__":
    if sys.argv[1] == "enter-worker":
        enter_worker(*sys.argv[2:6], sys.argv[6:])
    else:
        # The existing exact loopback/route probe must pass inside this root.
        sandbox_identity(int(sys.argv[2]), int(sys.argv[3]))
        subprocess.run([sys.argv[1]], check=True)
