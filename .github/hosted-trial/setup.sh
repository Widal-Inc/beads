#!/usr/bin/env bash
# Dedicated ephemeral runner only. No setup-bazel cache or home rc.
# Only fork-full may install executable-specific userns profiles.
set -euo pipefail
case "${1:-}" in
    "") ;;
    --fork-full) ;;
    *) echo "unknown setup mode" >&2; exit 2 ;;
esac
[[ $# -le 1 ]]
trial="$RUNNER_TEMP/hosted"
mkdir -p "$trial/bin"
cat > "$trial/probe" <<'EOF'
#!/usr/bin/env python3
import json
import os
import subprocess


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate link field")
    return fields


def invalid_constant(value):
    raise ValueError(f"invalid JSON constant {value}")


# An inherited sysfs mount can still list the host's interfaces. Ask
# netlink for the links visible in the probe's own network namespace.
os.environ["LC_ALL"] = "C"
links = subprocess.run(["ip", "-j", "link", "show"], check=True, capture_output=True)
rows = json.loads(links.stdout, object_pairs_hook=unique_fields, parse_constant=invalid_constant)
if links.stderr or not isinstance(rows, list) or len(rows) != 1 or not isinstance(rows[0], dict):
    raise SystemExit("expected exactly one network interface")
flags = rows[0].get("flags")
if (rows[0].get("ifname") != "lo" or not isinstance(flags, list)
        or not all(isinstance(flag, str) for flag in flags)
        or not {"LOOPBACK", "UP"}.issubset(flags)):
    raise SystemExit("expected an active loopback interface")

# A failed lookup proves isolation only for the expected kernel error.
route = subprocess.run(["ip", "route", "get", "1.1.1.1"], capture_output=True)
if (route.returncode != 2 or route.stdout
        or route.stderr.strip() != b"RTNETLINK answers: Network is unreachable"):
    raise SystemExit("could not confirm absence of an external route")
EOF
chmod +x "$trial/probe"
if [[ "${1:-}" == --fork-full ]]; then
    python3 -B .github/fork-ci/userns.py unshare /usr/bin/unshare
    [[ "$(readlink -f "$(command -v unshare)")" == /usr/bin/unshare ]]
fi
unshare --user --map-root-user --net -- bash -ec 'ip link set lo up; exec "$1"' probe "$trial/probe"
[[ "$(cat .bazelversion)" == 9.3.1 ]]
curl -fsSL --retry 2 --max-time 100 https://releases.bazel.build/9.3.1/release/bazel-9.3.1-linux-x86_64 -o "$trial/bin/bazel"
echo "7f775b54bbec487efaf0f49ccda1d2ed02cd34f582edfdd6aeeec76e39ef585c  $trial/bin/bazel" | sha256sum -c -
chmod +x "$trial/bin/bazel"
# The launcher also covers the upstream scripts' nested bazel calls.
mv "$trial/bin/bazel" "$trial/bin/pinned"
cat > "$trial/bin/bazel" <<'EOF'
#!/usr/bin/env bash
exec "$RUNNER_TEMP/hosted/bin/pinned" --nosystem_rc --nohome_rc --noworkspace_rc \
  --bazelrc="$GITHUB_WORKSPACE/.bazelrc" --bazelrc="$RUNNER_TEMP/hosted/local.rc" "$@"
EOF
chmod +x "$trial/bin/bazel"
cat > "$trial/local.rc" <<'EOF'
startup --host_jvm_args=-Xmx4g
build --jobs=2 --remote_cache= --remote_executor= --disk_cache= --noremote_upload_local_results
test --strategy=TestRunner=linux-sandbox --sandbox_default_allow_network=false
EOF
export PATH="$trial/bin:$PATH"
echo "$trial/bin" >> "$GITHUB_PATH"
install_base="$(bazel info install_base)"
if [[ "${1:-}" == --fork-full ]]; then
    python3 -B .github/fork-ci/userns.py linux-sandbox "$install_base/linux-sandbox"
fi
"$install_base/linux-sandbox" -N -- "$trial/probe"
