package fs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/steveyegge/beads/internal/git"
	"github.com/steveyegge/beads/internal/storage/domain"
)

type testSuite struct {
	suite.Suite
	origDir  string
	suiteDir string
}

func (s *testSuite) SetupSuite() {
	origDir, err := os.Getwd()
	s.Require().NoError(err, "SetupSuite: get working directory")
	s.origDir = origDir

	suiteDir, err := os.MkdirTemp("", "beads-fs-suite-*")
	s.Require().NoError(err, "SetupSuite: create temp dir")
	s.suiteDir = suiteDir

	s.Require().NoError(os.Chdir(suiteDir), "SetupSuite: chdir to non-git dir")
	git.ResetCaches()
}

func (s *testSuite) TearDownSuite() {
	if s.origDir != "" {
		_ = os.Chdir(s.origDir)
		git.ResetCaches()
	}
	if s.suiteDir != "" {
		_ = os.RemoveAll(s.suiteDir)
	}
}

func (s *testSuite) Ctx() context.Context {
	return context.Background()
}

func (s *testSuite) newRepo() (workDir, beadsDir string, repo domain.BeadsDirFSRepository) {
	s.T().Helper()
	workDir = s.T().TempDir()
	beadsDir = filepath.Join(workDir, ".beads")
	// Bind writes before construction, including tests of a missing directory.
	// TMPDIR can itself be inside a linked worktree; implicit Git discovery
	// would then select the main checkout's shared .beads instead of this fixture.
	s.T().Setenv("BEADS_DIR", beadsDir)
	repo = NewBeadsDirFSRepository(workDir, testTemplates())
	return
}

func testTemplates() domain.BeadsDirTemplates {
	return domain.BeadsDirTemplates{
		BeadsGitignore:           "# test beads gitignore\ndolt/\n",
		ProjectGitignoreHeader:   "# Beads test header",
		ProjectGitignorePatterns: []string{".dolt/", "*.db"},
		Readme:                   "# test readme\n",
	}
}

func TestDomainFS(t *testing.T) {
	suite.Run(t, &testSuite{})
}

// Run the actual writer suite with TMPDIR under a disposable linked worktree.
// Git resolves its common-dir outside TMPDIR, just as in the original incident.
func TestDomainFSInLinkedWorktree(t *testing.T) {
	root := t.TempDir()
	mainDir := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", mainDir, "-c", "core.hooksPath=" + root}, args...)...)
		cmd.Env = os.Environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "--quiet")
	runGit("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "fixture")
	runGit("worktree", "add", "--detach", linked)
	beadsDir := filepath.Join(mainDir, ".beads")
	if err := os.Mkdir(beadsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sentinels := map[string]string{
		"metadata.json": "{\"dolt_database\":\"untouched\",\"project_id\":\"sentinel\"}\n",
		"config.yaml":   "sentinel: unchanged\n",
	}
	for name, content := range sentinels {
		if err := os.WriteFile(filepath.Join(beadsDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(linked, "tmp")
	if err := os.Mkdir(tmp, 0o750); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestDomainFS$", "-test.v")
	cmd.Dir = linked
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "TMPDIR", "TMP", "TEMP", "BEADS_DIR", "BEADS_CEILING_DIRECTORIES", "GIT_CEILING_DIRECTORIES":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil || !strings.Contains(string(out), "--- PASS: TestDomainFS ") || strings.Contains(string(out), "--- SKIP:") {
		t.Errorf("writer suite did not pass completely: %v\n%s", runErr, out)
	}
	for name, content := range sentinels {
		got, err := os.ReadFile(filepath.Join(beadsDir, name))
		if err != nil || string(got) != content {
			t.Errorf("main checkout %s changed: %v", name, err)
		}
	}
	entries, err := os.ReadDir(beadsDir)
	if err != nil || len(entries) != len(sentinels) {
		t.Errorf("writer suite created main-checkout artifacts: %v (%d entries)", err, len(entries))
	}
}
