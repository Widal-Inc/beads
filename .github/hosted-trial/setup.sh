#!/usr/bin/env bash
# Dedicated ephemeral runner only. No setup-bazel cache, sudo or home rc.
set -euo pipefail
trial="$RUNNER_TEMP/hosted"
mkdir -p "$trial/bin"
cat > "$trial/probe" <<'EOF'
#!/usr/bin/env bash
set -eu
[[ "$(ls /sys/class/net)" == lo ]]
ip link show lo | grep -q 'UP'
if ip route get 1.1.1.1 2>/dev/null; then exit 1; fi
EOF
chmod +x "$trial/probe"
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
test --strategy=TestRunner=linux-sandbox --sandbox_default_allow_network=false --flaky_test_attempts=1
EOF
export PATH="$trial/bin:$PATH"
echo "$trial/bin" >> "$GITHUB_PATH"
install_base="$(bazel info install_base)"
"$install_base/linux-sandbox" -N -- "$trial/probe"
