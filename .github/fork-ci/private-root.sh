#!/usr/bin/env bash
# A dedicated hosted worker's private, read-only root directory must have
# a real owner inside Bazel's single-UID user namespace. Keep the standard
# linux-sandbox and the host's files, identities and permissions.
set -euo pipefail

private_namespace() {
    local current propagation
    current=$(readlink /proc/self/ns/mnt) || return 1
    propagation=$(findmnt -n -o PROPAGATION /) || return 1
    [[ "$1" =~ ^mnt:\[[0-9]+\]$ && "$current" =~ ^mnt:\[[0-9]+\]$ &&
       "$current" != "$1" && "$propagation" == private ]]
}

trusted_mount_parent() {
    [[ -d "$1" && ! -L "$1" && $(realpath -e -- "$1") == "$1" &&
       $(stat -c '%u:%g:%a' -- "$1") == 0:0:755 ]]
}

caller_groups() {
    awk '/^Groups:/ {found=1; for (i=2; i<=NF; i++) printf "%s%s", (i==2?"":","), $i}
         END {if (!found) exit 1}' "/proc/$1/status"
}

caller_identity() {
    local pid=$1 namespace=$2 uid=$3 gid=$4 groups=$5
    local actual_namespace actual_uid actual_gid actual_groups
    [[ "$pid" =~ ^[1-9][0-9]*$ && "$uid" =~ ^[1-9][0-9]*$ && "$gid" =~ ^[0-9]+$ ]] || return 1
    actual_namespace=$(readlink "/proc/$pid/ns/mnt") || return 1
    actual_uid=$(awk '/^Uid:/ {print $2, $3, $4, $5}' "/proc/$pid/status") || return 1
    actual_gid=$(awk '/^Gid:/ {print $2, $3, $4, $5}' "/proc/$pid/status") || return 1
    actual_groups=$(caller_groups "$pid") || return 1
    [[ "$actual_namespace" == "$namespace" && "$actual_uid" == "$uid $uid $uid $uid" &&
       "$actual_gid" == "$gid $gid $gid $gid" && "$actual_groups" == "$groups" ]]
}

worker_environment() {
    # Pass these values as data. Install them only after setpriv.
    worker_env=()
    local name
    for name in HOME PATH USER LOGNAME LANG LC_ALL CI GITHUB_ACTIONS \
        RUNNER_TEMP GITHUB_WORKSPACE GITHUB_RUN_ID GITHUB_RUN_ATTEMPT; do
        if [[ -v "$name" ]]; then
            worker_env+=("$name=${!name}")
        fi
    done
    [[ -n "${HOME:-}" && -n "${PATH:-}" && -n "${RUNNER_TEMP:-}" &&
       -n "${GITHUB_WORKSPACE:-}" && -n "${GITHUB_RUN_ID:-}" && -n "${GITHUB_RUN_ATTEMPT:-}" ]]
}

validate_worker_environment() {
    local value name
    local -A seen=()
    for value in "$@"; do
        [[ "$value" == *=* ]] || return 1
        name=${value%%=*}
        case "$name" in
            HOME|PATH|USER|LOGNAME|LANG|LC_ALL|CI|GITHUB_ACTIONS|RUNNER_TEMP|GITHUB_WORKSPACE|GITHUB_RUN_ID|GITHUB_RUN_ATTEMPT) ;;
            *) return 1 ;;
        esac
        [[ ! -v "seen[$name]" ]] || return 1
        seen[$name]=${value#*=}
    done
    for name in HOME PATH RUNNER_TEMP GITHUB_WORKSPACE GITHUB_RUN_ID GITHUB_RUN_ATTEMPT; do
        [[ -n "${seen[$name]:-}" ]] || return 1
    done
}

worker_etc() {
    # bd trusts a CA file only when it and every directory above it belong to
    # root or to the user, and in the single-UID user namespace root's files
    # have no real owner. Give the worker ($3) the system's CA bundle and its
    # directories in a copy ($2) of /etc ($1). Nothing else in the copy
    # changes owner or mode, and the host's /etc stays as it is.
    cp --archive -- "$1" "$2"
    # chown --no-dereference guards only the last path component, so refuse a
    # copy whose ssl or ssl/certs is itself a symbolic link.
    [[ ! -L "$2/ssl" && ! -L "$2/ssl/certs" ]] || return 1
    chown --no-dereference -- "$3" "$2" "$2/ssl" "$2/ssl/certs" "$2/ssl/certs/ca-certificates.crt"
}

# Offline controls can exercise the validation helpers without sudo.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

case "${1:-}" in
    http|backend|integration|cmd-dolt)
        [[ "${RUNNER_ENVIRONMENT:-}" == github-hosted && "${RUNNER_OS:-}" == Linux &&
           "${RUNNER_ARCH:-}" == X64 && "${GITHUB_REPOSITORY_ID:-}" == 1478909940 &&
           "${GITHUB_EVENT_NAME:-}" == pull_request && "${GITHUB_JOB:-}" == fork-full ]]
        [[ $# == 1 && $EUID != 0 ]]
        worker_environment
        namespace=$(readlink /proc/self/ns/mnt)
        identity=$(stat -c '%d:%i:%u:%g:%a' /)
        restriction=$(< /proc/sys/kernel/apparmor_restrict_unprivileged_userns)
        uid=$(id -u) gid=$(id -g)
        # /proc lists supplementary groups (id -G also includes effective GID).
        groups=$(caller_groups "$$")
        # The original Bazel daemon is stopped by the caller before entering
        # the new mount namespace. No global mount or userns policy change.
        status=0
        # sudo resets the environment. Bash privileged mode protects the small
        # bootstrap, which starts unshare and the mount helper with an empty
        # environment, a fixed PATH, and sudo's authenticated caller IDs.
        /usr/bin/sudo -n -- /bin/bash --noprofile --norc -p -c '
            exec /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin \
                SUDO_UID="$SUDO_UID" SUDO_GID="$SUDO_GID" \
                /usr/bin/unshare --mount --propagation private -- \
                /bin/bash --noprofile --norc -p "$@"
        ' bootstrap "$(realpath "$0")" --mount-root "$1" "$namespace" "$$" "$uid" "$gid" "$groups" "${worker_env[@]}" || status=$?
        [[ $(readlink /proc/self/ns/mnt) == "$namespace" && $(stat -c '%d:%i:%u:%g:%a' /) == "$identity" ]]
        [[ $(< /proc/sys/kernel/apparmor_restrict_unprivileged_userns) == "$restriction" ]]
        exit "$status"
        ;;
    --mount-root)
        [[ $# -ge 13 && $EUID == 0 && ${SUDO_UID:-0} =~ ^[1-9][0-9]*$ && ${SUDO_GID:-} =~ ^[0-9]+$ ]]
        lane=$2 namespace=$3 pid=$4 uid=$5 gid=$6 groups=$7
        shift 7
        [[ "$lane" == http || "$lane" == backend || "$lane" == integration || "$lane" == cmd-dolt ]]
        [[ "$uid" == "$SUDO_UID" && "$gid" == "$SUDO_GID" && "$groups" =~ ^([0-9]+(,[0-9]+)*)?$ ]]
        caller_identity "$pid" "$namespace" "$uid" "$gid" "$groups"
        validate_worker_environment "$@"
        # Prove isolation and trusted ancestry before creating any path.
        private_namespace "$namespace"
        trusted_mount_parent /
        trusted_mount_parent /run
        root=$(mktemp -d /run/beads-fork-root.XXXXXXXX)
        mounted=false
        cleanup() {
            if $mounted; then
                cd /
                umount --recursive -- "$root"
            fi
            rmdir -- "$root"
        }
        trap cleanup EXIT
        mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$root"
        mounted=true
        [[ $(findmnt -n -o FSTYPE --mountpoint "$root") == tmpfs ]]
        trusted_mount_parent "$root"
        # Recursive binds prune the new root mount rather than bind it under
        # itself. Preserve the original filesystem's other submounts.
        mount --make-unbindable "$root"
        shopt -s nullglob
        for source in /* /.[!.]* /..?*; do
            target="$root$source"
            # Preserve top-level symlinks as symlinks (Ubuntu merged /usr).
            if [[ -L "$source" ]]; then
                ln -s -- "$(readlink "$source")" "$target"
            elif [[ "$source" == /etc ]]; then
                worker_etc "$source" "$target" "$uid:$gid"
            elif [[ -d "$source" ]]; then
                mkdir -- "$target"
                mount --rbind "$source" "$target"
            elif [[ -f "$source" ]]; then
                touch -- "$target"
                mount --bind "$source" "$target"
            else
                echo "Unexpected filesystem root entry: $source" >&2
                exit 1
            fi
        done
        # Only the new tmpfs root itself changes owner, and in its copy of /etc
        # the CA bundle with its directories (worker_etc). All child mounts keep
        # their actual inode ownership. Detach the old namespace root so the
        # executable paths used by AppArmor and Bazel stay canonical.
        mount --make-private "$root"
        mkdir "$root/.beads-old-root"
        chown "$uid:$gid" "$root"
        chmod 0555 "$root"
        cd "$root"
        pivot_root . .beads-old-root
        cd /
        # The tmpfs was moved to /, exposing the original empty mountpoint
        # under the bound /run. Remove it before dropping privilege.
        mounted=false
        umount --lazy /.beads-old-root
        rmdir /.beads-old-root
        rmdir -- "$root"
        trap - EXIT
        mount -o remount,ro,nosuid,nodev tmpfs /
        group_args=(--clear-groups)
        if [[ -n "$groups" ]]; then
            group_args=(--groups "$groups")
        fi
        exec /usr/bin/setpriv --reuid "$uid" --regid "$gid" "${group_args[@]}" \
            --inh-caps=-all --ambient-caps=-all \
            /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin \
            /usr/bin/python3 -I -B "${BASH_SOURCE[0]%/*}/ownership.py" enter-worker \
            "$lane" "$uid" "$gid" "$groups" "$@"
        ;;
    *) exit 2 ;;
esac
