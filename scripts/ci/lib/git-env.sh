#!/usr/bin/env bash
# Shell helper that drops the git variables a git hook (or a `git -c` / `git -C`
# caller) leaves in the environment, so a test run from there cannot act on the
# repository that invoked it.
#
# Why: git exports GIT_DIR to every hook it runs, and from a linked worktree
# that value is absolute (<repo>/.git/worktrees/<name>). With it set, every git
# command a test runs in its own temp directory ignores that directory and acts
# on the real repository: test commits land on the pushing branch, test
# branches and config (core.bare, core.fsmonitor, user.name) land in the
# shared .git. Source this file, then call beads_clear_git_env before running
# any test.

if [[ -n "${BEADS_CI_GIT_ENV_SH_LOADED:-}" ]]; then
    return 0
fi
BEADS_CI_GIT_ENV_SH_LOADED=1

# beads_clear_git_env unsets every variable `git rev-parse --local-env-vars`
# lists (git's own list of the variables that are local to one repository),
# plus GIT_NAMESPACE, and the GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pairs
# that GIT_CONFIG_COUNT names. The list is static so it works where git is
# missing from PATH; scripts_test compares it with git's own, so a git release
# that adds a variable fails there.
#
# It leaves GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM, GIT_CONFIG_NOSYSTEM and
# GIT_CEILING_DIRECTORIES alone: test wrappers set those on purpose (a
# hermetic global config, a discovery fence).
beads_clear_git_env() {
    local name
    for name in \
        GIT_ALTERNATE_OBJECT_DIRECTORIES \
        GIT_COMMON_DIR \
        GIT_CONFIG \
        GIT_CONFIG_COUNT \
        GIT_CONFIG_PARAMETERS \
        GIT_DIR \
        GIT_GRAFT_FILE \
        GIT_IMPLICIT_WORK_TREE \
        GIT_INDEX_FILE \
        GIT_NAMESPACE \
        GIT_NO_REPLACE_OBJECTS \
        GIT_OBJECT_DIRECTORY \
        GIT_PREFIX \
        GIT_REPLACE_REF_BASE \
        GIT_SHALLOW_FILE \
        GIT_WORK_TREE; do
        unset "$name"
    done
    while IFS= read -r name; do
        case "$name" in
            GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_*) unset "$name" ;;
        esac
    done < <(compgen -e)
}
