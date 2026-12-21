package scripts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/pre-push-suite.sh is the push-time suite .githooks/pre-push runs
// when a pushed branch changes Go or Bazel inputs: bazel.yml's test lane
// (`bazel test //... --config=ci`), remotely when some rc names an executor,
// else through the read-only fork cache. Plain go test runs only when bazel
// cannot (or BD_PREPUSH_SUITE=go asks for it), and then under a banner, so
// a green push is never read as CI parity.

type prePushSuiteRun struct {
	out     string
	bazel   string
	make    string
	gitEnv  string // the GIT_* lines the fake bazel and make saw
	exitErr error
}

// runPrePushSuite runs the suite with fake bazel and make that log their
// arguments. announce is what the fake `bazel info --announce_rc` prints to
// stderr; bazel "missing" points BAZEL at a path that does not exist.
func runPrePushSuite(t *testing.T, bazel, announce string, env ...string) prePushSuiteRun {
	t.Helper()
	bash := requireHostTool(t, "bash")
	dir := t.TempDir()
	bazelLog := filepath.Join(dir, "bazel.log")
	makeLog := filepath.Join(dir, "make.log")
	gitEnvLog := filepath.Join(dir, "git-env.log")
	writeExecutable := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fakeBazel := writeExecutable("bazel", `if [ "$1" = info ]; then printf '%s\n' "$FAKE_ANNOUNCE" >&2; echo release 9; exit 0; fi
printf '%s\n' "$*" >>"`+bazelLog+`"
env | grep '^GIT_' >>"`+gitEnvLog+`" || true
`)
	fakeMake := writeExecutable("make", `printf '%s\n' "$*" >>"`+makeLog+`"
env | grep '^GIT_' >>"`+gitEnvLog+`" || true
`)
	if bazel == "missing" {
		fakeBazel = filepath.Join(dir, "no-such-bazel")
	}

	cmd := exec.Command(bash, filepath.Join(sourceRepoRoot(t), "scripts", "pre-push-suite.sh"))
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); name == "BD_PREPUSH_SUITE" {
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "BAZEL="+fakeBazel, "MAKE="+fakeMake, "FAKE_ANNOUNCE="+announce)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return strings.TrimSpace(string(data))
	}
	return prePushSuiteRun{out: string(out), bazel: read(bazelLog), make: read(makeLog), gitEnv: read(gitEnvLog), exitErr: err}
}

const announceWithExecutor = `INFO: Reading rc options for 'info' from /home/u/.bazelrc:
  Inherited 'build' options: --remote_executor=grpcs://rbe.example:443 --jobs=64`

const announceWithoutExecutor = `INFO: Reading rc options for 'info' from /w/.bazelrc:
  Inherited 'common' options: --enable_bzlmod`

func TestPrePushSuiteRunsBazelTestLane(t *testing.T) {
	for _, tc := range []struct {
		name, announce string
		env            []string
		want           string
	}{
		{"auto with an executor", announceWithExecutor, nil, "test //... --config=ci --config=remote-exec"},
		{"auto without an executor", announceWithoutExecutor, nil, "test //... --config=ci --config=fork-cache"},
		{"explicit cache", announceWithExecutor, []string{"BD_PREPUSH_SUITE=cache"}, "test //... --config=ci --config=fork-cache"},
		{"explicit rbe", announceWithExecutor, []string{"BD_PREPUSH_SUITE=rbe"}, "test //... --config=ci --config=remote-exec"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runPrePushSuite(t, "present", tc.announce, tc.env...)
			if run.exitErr != nil {
				t.Fatalf("suite failed: %v\n%s", run.exitErr, run.out)
			}
			if run.bazel != tc.want {
				t.Errorf("bazel ran %q, want %q\n%s", run.bazel, tc.want, run.out)
			}
			if run.make != "" {
				t.Errorf("make ran %q; the bazel suite needs no go fallback\n%s", run.make, run.out)
			}
		})
	}
}

func TestPrePushSuiteRbeWithoutExecutorFails(t *testing.T) {
	run := runPrePushSuite(t, "present", announceWithoutExecutor, "BD_PREPUSH_SUITE=rbe")
	if run.exitErr == nil || run.bazel != "" {
		t.Fatalf("BD_PREPUSH_SUITE=rbe without an executor: err %v, bazel ran %q\n%s", run.exitErr, run.bazel, run.out)
	}
}

func TestPrePushSuiteGoFallbackIsAnnounced(t *testing.T) {
	for _, tc := range []struct {
		name, bazel, why string
		env              []string
	}{
		{"bazel missing", "missing", "bazel is not installed", nil},
		{"explicit go", "present", "BD_PREPUSH_SUITE=go", []string{"BD_PREPUSH_SUITE=go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runPrePushSuite(t, tc.bazel, announceWithExecutor, tc.env...)
			if run.exitErr != nil {
				t.Fatalf("suite failed: %v\n%s", run.exitErr, run.out)
			}
			if run.make != "test-go" || run.bazel != "" {
				t.Errorf("ran make %q, bazel %q; want make test-go only\n%s", run.make, run.bazel, run.out)
			}
			for _, want := range []string{"NOT the bazel suite CI gates on", "why: " + tc.why, "bazel test //... --config=ci"} {
				if !strings.Contains(run.out, want) {
					t.Errorf("go fallback banner lacks %q:\n%s", want, run.out)
				}
			}
		})
	}
}

func TestPrePushSuiteRejectsUnknownMode(t *testing.T) {
	run := runPrePushSuite(t, "present", announceWithExecutor, "BD_PREPUSH_SUITE=sometimes")
	if run.exitErr == nil || run.bazel != "" || run.make != "" {
		t.Fatalf("unknown mode: err %v, bazel %q, make %q\n%s", run.exitErr, run.bazel, run.make, run.out)
	}
}

// The hook runs the suite only for branch pushes whose commits change Go or
// Bazel inputs; a tag push, a deletion, or a docs-only push skips it.
func TestPrePushHookRunsSuiteOnlyForGoChanges(t *testing.T) {
	body := readPolicyFile(t, sourceRepoRoot(t), ".githooks/pre-push")
	for _, want := range []string{
		`"$repo_root/scripts/pre-push-suite.sh" </dev/null`,
		"refs/tags/*) continue ;;",
		"'*.go'",
		"'*.bazel'",
	} {
		if !strings.Contains(body, want) {
			t.Errorf(".githooks/pre-push lacks %q", want)
		}
	}
	// Index the call line: the header comment names pre-push-suite.sh too, and
	// sits before the managed section wherever the call block is.
	managed := strings.Index(body, "# --- BEGIN BEADS INTEGRATION")
	suite := strings.Index(body, `"$repo_root/scripts/pre-push-suite.sh" </dev/null`)
	if managed < 0 || suite < 0 || suite > managed {
		t.Errorf(".githooks/pre-push must run the suite before the managed beads section")
	}
}

// TestPrePushHookRunsSuiteForLargeDiffs pushes a commit whose changed-name
// list is far larger than a pipe buffer. The hook runs under pipefail, so a
// `git diff | grep -q .` check reads such a push as "no Go changes": grep
// exits on the first line, git dies of SIGPIPE writing the rest, and the
// pipeline's status is git's failure. The suite must still run.
func TestPrePushHookRunsSuiteForLargeDiffs(t *testing.T) {
	bash := requireHostTool(t, "bash")
	repo := t.TempDir()
	// A PATH without bd, so the managed beads section is a no-op.
	bin := t.TempDir()
	for _, tool := range []string{"bash", "cat", "git", "grep"} {
		if err := os.Symlink(requireHostTool(t, tool), filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"PATH=" + bin,
		"HOME=" + repo,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "git"), args...)
		cmd.Dir = repo
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")

	marker := filepath.Join(t.TempDir(), "suite-ran")
	if err := os.MkdirAll(filepath.Join(repo, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	suite := "#!/usr/bin/env bash\n: >\"" + marker + "\"\n"
	if err := os.WriteFile(filepath.Join(repo, "scripts", "pre-push-suite.sh"), []byte(suite), 0o755); err != nil {
		t.Fatal(err)
	}
	// About 300 KB of names: several times any pipe buffer.
	pkg := filepath.Join(repo, "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 3000 {
		name := filepath.Join(pkg, fmt.Sprintf("a_long_file_name_that_inflates_the_changed_name_list_of_this_push_%04d.go", i))
		if err := os.WriteFile(name, []byte("package pkg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "large")
	head := git("rev-parse", "HEAD")

	// prePush runs the hook for a push of head over the remote's base and
	// reports whether it ran the suite.
	prePush := func(base, head string) bool {
		t.Helper()
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		cmd := exec.Command(bash, filepath.Join(sourceRepoRoot(t), ".githooks", "pre-push"), "origin", "https://example.com/r.git")
		cmd.Dir = repo
		cmd.Env = env
		cmd.Stdin = strings.NewReader("refs/heads/x " + head + " refs/heads/x " + base + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pre-push: %v\n%s", err, out)
		}
		_, err := os.Stat(marker)
		return err == nil
	}
	if !prePush(base, head) {
		t.Errorf("pre-push skipped the suite for a push changing 3000 Go files")
	}

	// A docs-only push over the large commit still skips the suite.
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("commit", "-q", "-m", "docs")
	if prePush(head, git("rev-parse", "HEAD")) {
		t.Errorf("pre-push ran the suite for a docs-only push")
	}
}

// leakedGitEnv is what git hands a hook run from a linked worktree, and a
// little more: the variables that name a repository, its index, objects and
// config, as KEY=value pairs naming repo (the pushing repository's git dir).
func leakedGitEnv(gitDir string) []string {
	return []string{
		"GIT_DIR=" + gitDir,
		"GIT_COMMON_DIR=" + filepath.Join(gitDir, "..", ".."),
		"GIT_INDEX_FILE=" + filepath.Join(gitDir, "index"),
		"GIT_WORK_TREE=" + filepath.Dir(gitDir),
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(gitDir, "..", "..", "objects"),
		"GIT_PREFIX=",
		"GIT_NAMESPACE=leaked",
		"GIT_CONFIG_PARAMETERS='test.leaked'='1'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=test.leaked",
		"GIT_CONFIG_VALUE_0=1",
	}
}

// repoScopedGitVars are the variables git scopes to one repository
// (`git rev-parse --local-env-vars`, plus GIT_NAMESPACE): the ones a test
// command must never inherit from a hook. TestClearGitEnvCoversGitsLocalEnvVars
// pins the clearing code to git's own list.
var repoScopedGitVars = map[string]bool{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_COMMON_DIR": true, "GIT_CONFIG": true,
	"GIT_CONFIG_COUNT": true, "GIT_CONFIG_PARAMETERS": true, "GIT_DIR": true,
	"GIT_GRAFT_FILE": true, "GIT_IMPLICIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_NAMESPACE": true, "GIT_NO_REPLACE_OBJECTS": true, "GIT_OBJECT_DIRECTORY": true,
	"GIT_PREFIX": true, "GIT_REPLACE_REF_BASE": true, "GIT_SHALLOW_FILE": true,
	"GIT_WORK_TREE": true,
}

// repoScopedGitLines returns the lines of env (KEY=value) that set a variable
// in repoScopedGitVars or a GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n>.
func repoScopedGitLines(env string) []string {
	var left []string
	for _, line := range strings.Split(env, "\n") {
		name, _, _ := strings.Cut(line, "=")
		if repoScopedGitVars[name] || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			left = append(left, line)
		}
	}
	return left
}

// The suite drops the git variables a hook leaves in the environment before
// it runs any test, in every mode: with GIT_DIR set, the git fixtures of the
// tests would act on the pushing repository instead of their own directory.
func TestPrePushSuiteClearsGitEnvInEveryMode(t *testing.T) {
	leaked := leakedGitEnv(filepath.Join(t.TempDir(), ".git", "worktrees", "wt"))
	for _, tc := range []struct {
		name, bazel, announce string
		env                   []string
		ran                   func(prePushSuiteRun) string
	}{
		{"go", "present", announceWithExecutor, []string{"BD_PREPUSH_SUITE=go"}, func(r prePushSuiteRun) string { return r.make }},
		{"go without bazel", "missing", announceWithExecutor, nil, func(r prePushSuiteRun) string { return r.make }},
		{"cache", "present", announceWithoutExecutor, []string{"BD_PREPUSH_SUITE=cache"}, func(r prePushSuiteRun) string { return r.bazel }},
		{"rbe", "present", announceWithExecutor, []string{"BD_PREPUSH_SUITE=rbe"}, func(r prePushSuiteRun) string { return r.bazel }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runPrePushSuite(t, tc.bazel, tc.announce, append(append([]string{}, leaked...), tc.env...)...)
			if run.exitErr != nil {
				t.Fatalf("suite failed: %v\n%s", run.exitErr, run.out)
			}
			if tc.ran(run) == "" {
				t.Fatalf("the suite ran no test command\n%s", run.out)
			}
			if left := repoScopedGitLines(run.gitEnv); len(left) > 0 {
				t.Errorf("the test command still saw git variables: %q", left)
			}
		})
	}
}

// bashOutput runs script under bash with env as its whole environment and
// returns its stdout.
func bashOutput(t *testing.T, env []string, script string) string {
	t.Helper()
	cmd := exec.Command(requireHostTool(t, "bash"), "-c", script)
	cmd.Dir = sourceRepoRoot(t)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	return string(out)
}

// beads_clear_git_env covers every variable git itself scopes to one
// repository, so a new git release that adds one fails here, not in a leaked
// push.
func TestClearGitEnvCoversGitsLocalEnvVars(t *testing.T) {
	git := requireHostTool(t, "git")
	cmd := exec.Command(git, "rev-parse", "--local-env-vars")
	cmd.Env = oracleAEnv()
	names, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse --local-env-vars: %v", err)
	}
	var env []string
	for _, name := range strings.Fields(string(names)) {
		env = append(env, name+"=leaked")
	}
	env = append(env, "GIT_NAMESPACE=leaked", "GIT_CONFIG_KEY_3=k", "GIT_CONFIG_VALUE_3=v",
		"GIT_CONFIG_GLOBAL=/kept/global", "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES=/kept")
	out := bashOutput(t, env, `source scripts/ci/lib/git-env.sh; beads_clear_git_env; env | grep '^GIT_' | sort`)
	want := "GIT_CEILING_DIRECTORIES=/kept\nGIT_CONFIG_GLOBAL=/kept/global\nGIT_CONFIG_NOSYSTEM=1\n"
	if out != want {
		t.Errorf("git variables left after beads_clear_git_env:\n%s\nwant:\n%s", out, want)
	}
}

// The hermetic test environment wrapper (scripts/test.sh, pr-core) clears
// them too, for a `make test-go` run from any hook or script.
func TestTestEnvEnterClearsGitEnv(t *testing.T) {
	out := bashOutput(t, append(leakedGitEnv("/leaked/.git/worktrees/wt"), "TMPDIR="+t.TempDir()),
		`source scripts/ci/lib/test-env.sh; beads_test_env_enter; env | grep '^GIT_' | sort`)
	for _, line := range repoScopedGitLines(out) {
		t.Errorf("beads_test_env_enter left %s", line)
	}
}

// TestPrePushHookLeavesThePushingRepositoryAlone runs the hook the way git
// runs it from a linked worktree (GIT_DIR names the worktree's admin
// directory, absolute) with a suite whose git fixtures behave like the tests
// that leaked: they run git in a temp directory of their own. Afterwards the
// pushing repository's config, refs, HEAD and index must be what they were.
func TestPrePushHookLeavesThePushingRepositoryAlone(t *testing.T) {
	bash := requireHostTool(t, "bash")
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A PATH without bd, so the managed beads section is a no-op.
	for _, tool := range []string{"bash", "cat", "git", "grep", "mktemp", "env", "sort"} {
		if err := os.Symlink(requireHostTool(t, tool), filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	identity := []string{
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
	base := append(oracleAEnv(identity...), "PATH="+bin, "HOME="+root, "TMPDIR="+root)
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "git"), args...)
		cmd.Dir = dir
		cmd.Env = base
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	main := filepath.Join(root, "main")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	git(main, "init", "-q", "-b", "main")
	git(main, "commit", "-q", "--allow-empty", "-m", "base")
	worktree := filepath.Join(root, "wt")
	git(main, "worktree", "add", "-q", "-b", "feature", worktree)
	if err := os.WriteFile(filepath.Join(worktree, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(worktree, "add", "a.go")
	git(worktree, "commit", "-q", "-m", "go change")
	head := git(worktree, "rev-parse", "HEAD")
	adminDir := git(worktree, "rev-parse", "--absolute-git-dir")

	envSeen := filepath.Join(root, "suite-env")
	suite := `#!/usr/bin/env bash
set -eu
env | grep '^GIT_' >"` + envSeen + `" || true
# What the leaking tests did: git fixtures run in a directory of their own.
dir="$(mktemp -d)"
cd "$dir"
git init -q -b main
git config user.name t
git config user.email t@example.com
git commit -q --allow-empty -m "init"
git branch leaked-branch
git checkout -q -b leaked-checkout
git update-ref refs/heads/decoy/leaked HEAD
git config test.value leaked
git config core.fsmonitor "$dir/fsmonitor"
git config core.bare true
`
	if err := os.MkdirAll(filepath.Join(worktree, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "scripts", "pre-push-suite.sh"), []byte(suite), 0o755); err != nil {
		t.Fatal(err)
	}

	// snapshot is everything the leak rewrote: the shared config, every ref,
	// both HEADs, the worktree's index, and the registered worktrees.
	snapshot := func() string {
		t.Helper()
		config, err := os.ReadFile(filepath.Join(main, ".git", "config"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join([]string{
			string(config),
			git(main, "for-each-ref"),
			git(main, "symbolic-ref", "HEAD"),
			git(main, "rev-parse", "HEAD"),
			git(worktree, "symbolic-ref", "HEAD"),
			git(worktree, "rev-parse", "HEAD"),
			git(worktree, "ls-files", "-s"),
			git(main, "worktree", "list", "--porcelain"),
		}, "\n--\n")
	}
	before := snapshot()

	hook := filepath.Join(sourceRepoRoot(t), ".githooks", "pre-push")
	cmd := exec.Command(bash, hook, "origin", "https://example.com/r.git")
	cmd.Dir = worktree
	cmd.Env = append(append([]string{}, base...), leakedGitEnvFor(adminDir, main, worktree)...)
	cmd.Stdin = strings.NewReader("refs/heads/feature " + head + " refs/heads/feature 0000000000000000000000000000000000000000\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pre-push: %v\n%s", err, out)
	}

	if _, err := os.Stat(envSeen); err != nil {
		t.Fatalf("the hook did not run the suite: %v", err)
	}
	seen, err := os.ReadFile(envSeen)
	if err != nil {
		t.Fatal(err)
	}
	if left := repoScopedGitLines(string(seen)); len(left) > 0 {
		t.Errorf("the suite still saw git variables: %q", left)
	}
	if after := snapshot(); after != before {
		t.Errorf("the push-time suite changed the pushing repository:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// leakedGitEnvFor is leakedGitEnv for a real linked worktree: git exports
// GIT_DIR (and nothing that names the index or work tree) to a hook there, and
// the rest are what a shell or wrapper might add on top.
func leakedGitEnvFor(adminDir, main, worktree string) []string {
	return []string{
		"GIT_DIR=" + adminDir,
		"GIT_COMMON_DIR=" + filepath.Join(main, ".git"),
		"GIT_INDEX_FILE=" + filepath.Join(adminDir, "index"),
		"GIT_WORK_TREE=" + worktree,
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(main, ".git", "objects"),
		"GIT_NAMESPACE=leaked",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=test.leaked",
		"GIT_CONFIG_VALUE_0=1",
	}
}
