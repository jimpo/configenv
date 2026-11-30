package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMain(m *testing.M) {
	tmpHome, err := os.MkdirTemp("", "dotlink-test-home-*")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("HOME", tmpHome)
	_ = os.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	_ = os.Setenv("JJ_CONFIG", "/dev/null")

	code := m.Run()
	_ = os.RemoveAll(tmpHome)
	os.Exit(code)
}

func runTool(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	// Temporarily run in dir if relative paths / cwd are exercised, or pass dir explicitly.
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if dir != "" {
		if err := os.Chdir(dir); err != nil {
			t.Fatalf("chdir %s: %v", dir, err)
		}
		defer func() {
			if err := os.Chdir(oldWd); err != nil {
				t.Fatalf("restore chdir: %v", err)
			}
		}()
	}
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func execVCS(t *testing.T, dir, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v in %s failed: %v\n%s", bin, args, dir, err, string(out))
	}
	return string(out)
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	execVCS(t, dir, "git", "init", "-b", "main")
	execVCS(t, dir, "git", "config", "user.name", "Test User")
	execVCS(t, dir, "git", "config", "user.email", "test@example.com")
	writeTestFile(t, filepath.Join(dir, "README.md"), "repo\n")
	execVCS(t, dir, "git", "add", "README.md")
	execVCS(t, dir, "git", "commit", "-m", "initial")
}

func initJJColocatedRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	execVCS(t, dir, "jj", "git", "init", "--colocate")
	execVCS(t, dir, "git", "config", "user.name", "Test User")
	execVCS(t, dir, "git", "config", "user.email", "test@example.com")
	execVCS(t, dir, "jj", "config", "set", "--repo", "user.name", "Test User")
	execVCS(t, dir, "jj", "config", "set", "--repo", "user.email", "test@example.com")
	writeTestFile(t, filepath.Join(dir, "README.md"), "repo\n")
	execVCS(t, dir, "jj", "commit", "-m", "initial")
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertSymlinkTarget(t *testing.T, linkPath, expectedTarget, expectedContent string) {
	t.Helper()
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("lstat %s: %v", linkPath, err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", linkPath)
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", linkPath, err)
	}
	if target != expectedTarget {
		t.Fatalf("symlink %s target = %q, want %q", linkPath, target, expectedTarget)
	}
	data, err := os.ReadFile(linkPath)
	if err != nil {
		t.Fatalf("read symlinked file %s: %v", linkPath, err)
	}
	if string(data) != expectedContent {
		t.Fatalf("content of %s = %q, want %q", linkPath, string(data), expectedContent)
	}
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, got err=%v", path, err)
	}
}

func assertGitClean(t *testing.T, dir string) {
	t.Helper()
	out := execVCS(t, dir, "git", "status", "--porcelain")
	if strings.TrimSpace(out) != "" {
		t.Fatalf("expected clean git status in %s, got:\n%s", dir, out)
	}
}

func assertJJClean(t *testing.T, dir string) {
	t.Helper()
	out := execVCS(t, dir, "jj", "status")
	if !strings.Contains(out, "The working copy has no changes.") {
		t.Fatalf("expected clean jj status in %s, got:\n%s", dir, out)
	}
}

func TestPlainGitHappyPathAndIdempotency(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	overlay := filepath.Join(root, "overlay")
	initGitRepo(t, repo)

	writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "a.md"), "rule a\n")
	writeTestFile(t, filepath.Join(overlay, "dot-claude", "dot-flag"), "flag\n")
	writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "claude local\n")
	writeTestFile(t, filepath.Join(overlay, ".envrc"), "use flake\n")
	writeTestFile(t, filepath.Join(overlay, "my-dot-file"), "keep name\n")
	writeTestFile(t, filepath.Join(overlay, "dot-"), "edge dot-\n")
	writeTestFile(t, filepath.Join(overlay, "dot-."), "edge dot-.\n")

	// Ignored overlay files
	writeTestFile(t, filepath.Join(overlay, ".git", "config"), "ignored\n")
	writeTestFile(t, filepath.Join(overlay, ".jj", "repo", "x"), "ignored\n")
	writeTestFile(t, filepath.Join(overlay, ".DS_Store"), "ignored\n")
	writeTestFile(t, filepath.Join(overlay, ".gitignore"), "ignored\n")
	writeTestFile(t, filepath.Join(overlay, ".gitattributes"), "ignored\n")
	writeTestFile(t, filepath.Join(overlay, ".gitmodules"), "ignored\n")

	if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runTool(t, repo, "apply", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit = %d, stderr=%s", code, stderr)
	}
	assertNotExist(t, filepath.Join(repo, "CLAUDE.local.md"))

	// Implicit apply and flags after TARGET_DIR
	code, _, stderr = runTool(t, root, repo, "--quiet")
	if code != 0 {
		t.Fatalf("apply exit = %d, stderr=%s", code, stderr)
	}

	resolvedRepo, _ := evalSymlinksClean(repo)
	assertSymlinkTarget(t, filepath.Join(repo, ".agents", "rules", "a.md"),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-agents", "rules", "a.md"), "rule a\n")
	assertSymlinkTarget(t, filepath.Join(repo, ".claude", ".flag"),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-claude", "dot-flag"), "flag\n")
	assertSymlinkTarget(t, filepath.Join(repo, "CLAUDE.local.md"),
		filepath.Join(resolvedRepo, ".dotfiles", "CLAUDE.local.md"), "claude local\n")
	assertSymlinkTarget(t, filepath.Join(repo, ".envrc"),
		filepath.Join(resolvedRepo, ".dotfiles", ".envrc"), "use flake\n")
	assertSymlinkTarget(t, filepath.Join(repo, "my-dot-file"),
		filepath.Join(resolvedRepo, ".dotfiles", "my-dot-file"), "keep name\n")
	assertSymlinkTarget(t, filepath.Join(repo, "dot-"),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-"), "edge dot-\n")
	assertSymlinkTarget(t, filepath.Join(repo, "dot-."),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-."), "edge dot-.\n")

	assertNotExist(t, filepath.Join(repo, ".DS_Store"))
	assertNotExist(t, filepath.Join(repo, ".gitignore"))
	assertNotExist(t, filepath.Join(repo, ".gitattributes"))
	assertNotExist(t, filepath.Join(repo, ".gitmodules"))
	assertGitClean(t, repo)

	// Idempotent re-run
	excludePath := filepath.Join(repo, ".git", "info", "exclude")
	beforeBytes, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runTool(t, repo)
	if code != 0 {
		t.Fatalf("second apply exit = %d, stderr=%s", code, stderr)
	}
	if !strings.Contains(stdout, "exclude updated=false") {
		t.Fatalf("expected exclude updated=false on idempotent run, got: %s", stdout)
	}
	afterBytes, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("exclude changed on idempotent re-run")
	}

	code, _, stderr = runTool(t, repo, "status")
	if code != 0 {
		t.Fatalf("status exit = %d, stderr=%s", code, stderr)
	}
}

func TestComposableSharedLayersAndSymlinkCycles(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	overlay := filepath.Join(root, "overlays", "proj")
	shared := filepath.Join(root, "shared", "skills", "common")
	initGitRepo(t, repo)

	writeTestFile(t, filepath.Join(shared, "SKILL.md"), "shared skill\n")
	if err := os.MkdirAll(filepath.Join(overlay, "dot-claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(overlay, "dot-agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Reference same shared directory from two different paths (not a cycle).
	if err := os.Symlink("../../../../shared/skills/common", filepath.Join(overlay, "dot-claude", "skills", "common")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(overlay, "dot-agents", "skills", "common")); err != nil {
		t.Fatal(err)
	}
	// Directory symlink cycle back to overlay root + self-referential symlink + broken symlink.
	if err := os.Symlink(overlay, filepath.Join(overlay, "dot-claude", "loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("selfloop", filepath.Join(overlay, "selfloop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("does-not-exist", filepath.Join(overlay, "broken.md")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runTool(t, repo, "apply")
	if code != 0 {
		t.Fatalf("apply exit = %d, stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "symlink cycle") {
		t.Fatalf("expected symlink cycle warning, got stderr=%s", stderr)
	}
	if !strings.Contains(stderr, "broken symlink") {
		t.Fatalf("expected broken symlink warning, got stderr=%s", stderr)
	}

	resolvedRepo, _ := evalSymlinksClean(repo)
	assertSymlinkTarget(t, filepath.Join(repo, ".claude", "skills", "common", "SKILL.md"),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-claude", "skills", "common", "SKILL.md"), "shared skill\n")
	assertSymlinkTarget(t, filepath.Join(repo, ".agents", "skills", "common", "SKILL.md"),
		filepath.Join(resolvedRepo, ".dotfiles", "dot-agents", "skills", "common", "SKILL.md"), "shared skill\n")
	assertNotExist(t, filepath.Join(repo, "broken.md"))
	assertNotExist(t, filepath.Join(repo, "selfloop"))
	assertGitClean(t, repo)
}

func TestGitWorktreesSyncPruneAndMissingWorktree(t *testing.T) {
	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wt1 := filepath.Join(root, "wt1")
	wtGone := filepath.Join(root, "wt-gone")
	overlay := filepath.Join(root, "overlay")
	initGitRepo(t, mainRepo)

	execVCS(t, mainRepo, "git", "worktree", "add", wt1, "-b", "wt1")
	execVCS(t, mainRepo, "git", "worktree", "add", wtGone, "-b", "wt-gone")
	if err := os.RemoveAll(wtGone); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "old.md"), "old\n")
	writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "local\n")
	if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	// Run from wt1 to verify discovery from secondary worktree.
	code, _, stderr := runTool(t, wt1, "apply")
	if code != 0 {
		t.Fatalf("apply from wt1 exit = %d, stderr=%s", code, stderr)
	}

	resolvedMain, _ := evalSymlinksClean(mainRepo)
	assertSymlinkTarget(t, filepath.Join(mainRepo, ".agents", "rules", "old.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "old.md"), "old\n")
	assertSymlinkTarget(t, filepath.Join(wt1, ".agents", "rules", "old.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "old.md"), "old\n")
	assertGitClean(t, mainRepo)
	assertGitClean(t, wt1)

	// Add a file and delete old.md from overlay, then apply once from main.
	if err := os.Remove(filepath.Join(overlay, "dot-agents", "rules", "old.md")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "new.md"), "new\n")

	code, _, stderr = runTool(t, mainRepo, "apply")
	if code != 0 {
		t.Fatalf("second apply exit = %d, stderr=%s", code, stderr)
	}

	assertNotExist(t, filepath.Join(mainRepo, ".agents", "rules", "old.md"))
	assertNotExist(t, filepath.Join(wt1, ".agents", "rules", "old.md"))
	assertSymlinkTarget(t, filepath.Join(mainRepo, ".agents", "rules", "new.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "new.md"), "new\n")
	assertSymlinkTarget(t, filepath.Join(wt1, ".agents", "rules", "new.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "new.md"), "new\n")
	assertGitClean(t, mainRepo)
	assertGitClean(t, wt1)

	// Verify empty parent directory pruning when all files under a subdir are removed.
	if err := os.RemoveAll(filepath.Join(overlay, "dot-agents")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runTool(t, mainRepo, "apply")
	if code != 0 {
		t.Fatalf("third apply exit = %d, stderr=%s", code, stderr)
	}
	assertNotExist(t, filepath.Join(mainRepo, ".agents"))
	assertNotExist(t, filepath.Join(wt1, ".agents"))
	assertGitClean(t, mainRepo)
	assertGitClean(t, wt1)
}

func TestBareGitRepoWorktrees(t *testing.T) {
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	bare := filepath.Join(root, "repo.git")
	wt1 := filepath.Join(root, "wt1")
	wt2 := filepath.Join(root, "wt2")
	overlay := filepath.Join(root, "overlay")

	initGitRepo(t, seed)
	execVCS(t, root, "git", "clone", "--bare", seed, bare)
	execVCS(t, bare, "git", "worktree", "add", wt1, "-b", "wt1")
	execVCS(t, bare, "git", "worktree", "add", wt2, "-b", "wt2")

	writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "bare overlay\n")
	if err := os.Symlink(overlay, filepath.Join(bare, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runTool(t, wt1, "apply")
	if code != 0 {
		t.Fatalf("apply in bare repo worktree exit = %d, stderr=%s", code, stderr)
	}

	resolvedBare, _ := evalSymlinksClean(bare)
	assertSymlinkTarget(t, filepath.Join(wt1, "CLAUDE.local.md"),
		filepath.Join(resolvedBare, ".dotfiles", "CLAUDE.local.md"), "bare overlay\n")
	assertSymlinkTarget(t, filepath.Join(wt2, "CLAUDE.local.md"),
		filepath.Join(resolvedBare, ".dotfiles", "CLAUDE.local.md"), "bare overlay\n")
	assertGitClean(t, wt1)
	assertGitClean(t, wt2)
}

func TestJJColocatedAndSecondaryWorkspaces(t *testing.T) {
	root := t.TempDir()
	mainRepo := filepath.Join(root, "jj-main")
	ws1 := filepath.Join(root, "jj-ws1")
	wsGone := filepath.Join(root, "jj-ws-gone")
	overlay := filepath.Join(root, "overlay")
	initJJColocatedRepo(t, mainRepo)

	execVCS(t, mainRepo, "jj", "workspace", "add", ws1)
	execVCS(t, mainRepo, "jj", "workspace", "add", wsGone)
	if err := os.RemoveAll(wsGone); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "jj.md"), "jj rule\n")
	writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "jj local\n")
	if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	// Run from secondary non-colocated jj workspace.
	code, _, stderr := runTool(t, ws1, "apply")
	if code != 0 {
		t.Fatalf("apply from jj-ws1 exit = %d, stderr=%s", code, stderr)
	}

	resolvedMain, _ := evalSymlinksClean(mainRepo)
	assertSymlinkTarget(t, filepath.Join(mainRepo, ".agents", "rules", "jj.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "jj.md"), "jj rule\n")
	assertSymlinkTarget(t, filepath.Join(ws1, ".agents", "rules", "jj.md"),
		filepath.Join(resolvedMain, ".dotfiles", "dot-agents", "rules", "jj.md"), "jj rule\n")
	assertJJClean(t, mainRepo)
	assertJJClean(t, ws1)

	// Delete file from overlay and run from main; verify ws1 stays clean in jj status.
	if err := os.Remove(filepath.Join(overlay, "dot-agents", "rules", "jj.md")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runTool(t, mainRepo, "apply")
	if code != 0 {
		t.Fatalf("second jj apply exit = %d, stderr=%s", code, stderr)
	}

	assertNotExist(t, filepath.Join(mainRepo, ".agents"))
	assertNotExist(t, filepath.Join(ws1, ".agents"))
	assertJJClean(t, mainRepo)
	assertJJClean(t, ws1)
}

func TestConflictsTrackedUntrackedAndSourceCollision(t *testing.T) {
	t.Run("git tracked and untracked", func(t *testing.T) {
		root := t.TempDir()
		mainRepo := filepath.Join(root, "main")
		wt1 := filepath.Join(root, "wt1")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, mainRepo)

		// Track conflict.md on wt1 branch only.
		execVCS(t, mainRepo, "git", "worktree", "add", wt1, "-b", "wt1")
		writeTestFile(t, filepath.Join(wt1, "tracked.md"), "upstream tracked\n")
		execVCS(t, wt1, "git", "add", "tracked.md")
		execVCS(t, wt1, "git", "commit", "-m", "track file")

		// Untracked file and directory in mainRepo.
		writeTestFile(t, filepath.Join(mainRepo, "untracked.md"), "local untracked\n")
		if err := os.MkdirAll(filepath.Join(mainRepo, "dirconflict"), 0o755); err != nil {
			t.Fatal(err)
		}

		writeTestFile(t, filepath.Join(overlay, "tracked.md"), "overlay tracked\n")
		writeTestFile(t, filepath.Join(overlay, "untracked.md"), "overlay untracked\n")
		writeTestFile(t, filepath.Join(overlay, "dirconflict"), "overlay file\n")
		writeTestFile(t, filepath.Join(overlay, "ok.md"), "ok\n")
		if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		// Without --force: tracked, untracked, and dir conflicts -> exit 2, ok.md still linked.
		code, _, _ := runTool(t, mainRepo, "apply")
		if code != 2 {
			t.Fatalf("expected exit 2 on conflicts, got %d", code)
		}
		resolvedMain, _ := evalSymlinksClean(mainRepo)
		assertSymlinkTarget(t, filepath.Join(mainRepo, "ok.md"),
			filepath.Join(resolvedMain, ".dotfiles", "ok.md"), "ok\n")
		assertSymlinkTarget(t, filepath.Join(wt1, "ok.md"),
			filepath.Join(resolvedMain, ".dotfiles", "ok.md"), "ok\n")
		assertSymlinkTarget(t, filepath.Join(mainRepo, "tracked.md"),
			filepath.Join(resolvedMain, ".dotfiles", "tracked.md"), "overlay tracked\n")

		// Tracked file in wt1 untouched.
		data, err := os.ReadFile(filepath.Join(wt1, "tracked.md"))
		if err != nil || string(data) != "upstream tracked\n" {
			t.Fatalf("wt1 tracked.md modified: %q, err=%v", string(data), err)
		}
		// Untracked file in mainRepo untouched.
		data, err = os.ReadFile(filepath.Join(mainRepo, "untracked.md"))
		if err != nil || string(data) != "local untracked\n" {
			t.Fatalf("main untracked.md modified: %q, err=%v", string(data), err)
		}

		// With --force: untracked.md is replaced, tracked.md in wt1 and dirconflict in main stay untouched -> exit 2.
		code, _, _ = runTool(t, mainRepo, "apply", "--force")
		if code != 2 {
			t.Fatalf("expected exit 2 with tracked+dir conflict under --force, got %d", code)
		}
		assertSymlinkTarget(t, filepath.Join(mainRepo, "untracked.md"),
			filepath.Join(resolvedMain, ".dotfiles", "untracked.md"), "overlay untracked\n")
		data, err = os.ReadFile(filepath.Join(wt1, "tracked.md"))
		if err != nil || string(data) != "upstream tracked\n" {
			t.Fatalf("wt1 tracked.md overwritten by --force: %q", string(data))
		}

		// Remove dirconflict and tracked.md from overlay -> clean exit 0 on --force replacement.
		_ = os.Remove(filepath.Join(overlay, "dirconflict"))
		_ = os.Remove(filepath.Join(overlay, "tracked.md"))
		code, _, stderr := runTool(t, mainRepo, "apply", "--force")
		if code != 0 {
			t.Fatalf("expected exit 0 once tracked/dir conflicts removed, got %d: %s", code, stderr)
		}
	})

	t.Run("jj tracked conflict never overwritten", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "jj-repo")
		overlay := filepath.Join(root, "overlay")
		initJJColocatedRepo(t, repo)

		writeTestFile(t, filepath.Join(repo, "CLAUDE.md"), "repo tracked\n")
		execVCS(t, repo, "jj", "commit", "-m", "track CLAUDE.md")

		writeTestFile(t, filepath.Join(overlay, "CLAUDE.md"), "overlay\n")
		writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "local\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		code, _, _ := runTool(t, repo, "apply", "--force")
		if code != 2 {
			t.Fatalf("expected exit 2 for jj tracked conflict, got %d", code)
		}
		data, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md"))
		if err != nil || string(data) != "repo tracked\n" {
			t.Fatalf("jj tracked file overwritten: %q", string(data))
		}
		resolvedRepo, _ := evalSymlinksClean(repo)
		assertSymlinkTarget(t, filepath.Join(repo, "CLAUDE.local.md"),
			filepath.Join(resolvedRepo, ".dotfiles", "CLAUDE.local.md"), "local\n")
	})

	t.Run("source collision aborts without mutating", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		writeTestFile(t, filepath.Join(overlay, "dot-foo"), "a\n")
		writeTestFile(t, filepath.Join(overlay, ".foo"), "b\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		code, _, stderr := runTool(t, repo, "apply")
		if code != 1 {
			t.Fatalf("expected exit 1 on source collision, got %d", code)
		}
		if !strings.Contains(stderr, "collision") {
			t.Fatalf("expected collision error, got: %s", stderr)
		}
		assertNotExist(t, filepath.Join(repo, ".foo"))
	})
}

func TestExcludeRobustnessSpecialCharsAndConcurrency(t *testing.T) {
	t.Run("preserve surrounding excludes and special chars", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		excludePath := filepath.Join(repo, ".git", "info", "exclude")
		preContent := "# hand-written before\n*.swp\n"
		if err := os.WriteFile(excludePath, []byte(preContent), 0o644); err != nil {
			t.Fatal(err)
		}

		specialNames := []string{
			"[test].txt",
			"star*.txt",
			"trail ",
			"quest?.txt",
			"#hash.txt",
			"!bang.txt",
		}
		for _, name := range specialNames {
			writeTestFile(t, filepath.Join(overlay, name), name+"\n")
		}
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		code, _, stderr := runTool(t, repo, "apply")
		if code != 0 {
			t.Fatalf("apply exit = %d, stderr=%s", code, stderr)
		}
		assertGitClean(t, repo)

		// Append hand-written rule after managed block and re-apply.
		curExclude, err := os.ReadFile(excludePath)
		if err != nil {
			t.Fatal(err)
		}
		afterRule := "# hand-written after\n*.bak\n"
		if err := os.WriteFile(excludePath, append(curExclude, []byte(afterRule)...), 0o644); err != nil {
			t.Fatal(err)
		}

		// Delete all special files and verify clean round-trip pruning.
		for _, name := range specialNames {
			if err := os.Remove(filepath.Join(overlay, name)); err != nil {
				t.Fatal(err)
			}
		}
		code, _, stderr = runTool(t, repo, "apply")
		if code != 0 {
			t.Fatalf("prune apply exit = %d, stderr=%s", code, stderr)
		}
		for _, name := range specialNames {
			assertNotExist(t, filepath.Join(repo, name))
		}
		assertGitClean(t, repo)

		updatedExclude, err := os.ReadFile(excludePath)
		if err != nil {
			t.Fatal(err)
		}
		s := string(updatedExclude)
		if !strings.HasPrefix(s, preContent) || !strings.HasSuffix(s, afterRule) {
			t.Fatalf("surrounding exclude rules not preserved verbatim:\n%s", s)
		}
	})

	t.Run("corrupted single marker aborts safely", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		excludePath := filepath.Join(repo, ".git", "info", "exclude")
		corrupt := "*.log\n" + excludeStartMarker + "\n/.dotfiles\n"
		if err := os.WriteFile(excludePath, []byte(corrupt), 0o644); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(overlay, "a.txt"), "a\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		code, _, stderr := runTool(t, repo, "apply")
		if code != 1 {
			t.Fatalf("expected exit 1 on corrupted marker, got %d (stderr=%s)", code, stderr)
		}
		got, err := os.ReadFile(excludePath)
		if err != nil || string(got) != corrupt {
			t.Fatalf("corrupted exclude file was modified:\n%s", string(got))
		}
		assertNotExist(t, filepath.Join(repo, "a.txt"))
	})

	t.Run("concurrent apply invocations serialize under flock", func(t *testing.T) {
		root := t.TempDir()
		mainRepo := filepath.Join(root, "main")
		wt1 := filepath.Join(root, "wt1")
		wt2 := filepath.Join(root, "wt2")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, mainRepo)
		execVCS(t, mainRepo, "git", "worktree", "add", wt1, "-b", "wt1")
		execVCS(t, mainRepo, "git", "worktree", "add", wt2, "-b", "wt2")

		writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "r1.md"), "r1\n")
		writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "r2.md"), "r2\n")
		writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "local\n")
		if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		dirs := []string{mainRepo, wt1, wt2, mainRepo, wt1, wt2}
		var wg sync.WaitGroup
		errs := make(chan int, len(dirs))
		for _, d := range dirs {
			d := d
			wg.Add(1)
			go func() {
				defer wg.Done()
				var out, errBuf bytes.Buffer
				code := run([]string{"apply", d, "--quiet"}, &out, &errBuf)
				if code != 0 {
					t.Logf("concurrent apply in %s failed (%d): %s", d, code, errBuf.String())
					errs <- code
				}
			}()
		}
		wg.Wait()
		close(errs)
		for c := range errs {
			t.Fatalf("concurrent apply failed with exit code %d", c)
		}

		assertGitClean(t, mainRepo)
		assertGitClean(t, wt1)
		assertGitClean(t, wt2)
		code, _, stderr := runTool(t, mainRepo, "status")
		if code != 0 {
			t.Fatalf("status after concurrent apply exit = %d, stderr=%s", code, stderr)
		}
	})
}

func TestStatusDryRunCurrentAndClean(t *testing.T) {
	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wt1 := filepath.Join(root, "wt1")
	overlay := filepath.Join(root, "overlay")
	initGitRepo(t, mainRepo)
	execVCS(t, mainRepo, "git", "worktree", "add", wt1, "-b", "wt1")

	writeTestFile(t, filepath.Join(overlay, "dot-agents", "rules", "a.md"), "a\n")
	writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "local\n")
	if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	// --dry-run makes zero changes
	excludePath := filepath.Join(mainRepo, ".git", "info", "exclude")
	origExclude, _ := os.ReadFile(excludePath)
	code, _, stderr := runTool(t, mainRepo, "apply", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit = %d, stderr=%s", code, stderr)
	}
	assertNotExist(t, filepath.Join(mainRepo, "CLAUDE.local.md"))
	afterDryExclude, _ := os.ReadFile(excludePath)
	if !bytes.Equal(origExclude, afterDryExclude) {
		t.Fatalf("dry-run modified info/exclude")
	}

	// status reports drift (exit 1) before apply
	code, _, _ = runTool(t, mainRepo, "status")
	if code != 1 {
		t.Fatalf("expected status exit 1 before apply, got %d", code)
	}

	// apply --current only links current workspace (wt1)
	code, _, stderr = runTool(t, wt1, "apply", "--current")
	if code != 0 {
		t.Fatalf("apply --current exit = %d, stderr=%s", code, stderr)
	}
	resolvedMain, _ := evalSymlinksClean(mainRepo)
	assertSymlinkTarget(t, filepath.Join(wt1, "CLAUDE.local.md"),
		filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "local\n")
	assertNotExist(t, filepath.Join(mainRepo, "CLAUDE.local.md"))

	// Full apply syncs all workspaces; status exits 0
	code, _, stderr = runTool(t, mainRepo, "apply")
	if code != 0 {
		t.Fatalf("full apply exit = %d, stderr=%s", code, stderr)
	}
	code, _, stderr = runTool(t, mainRepo, "status")
	if code != 0 {
		t.Fatalf("expected status exit 0 when synced, got %d (stderr=%s)", code, stderr)
	}

	// Unowned symlink is preserved by clean.
	if err := os.Symlink("/tmp/external", filepath.Join(mainRepo, "unowned-link")); err != nil {
		t.Fatal(err)
	}

	// clean --current unlinks only wt1 and preserves exclude while .dotfiles exists
	code, _, stderr = runTool(t, wt1, "clean", "--current")
	if code != 0 {
		t.Fatalf("clean --current exit = %d, stderr=%s", code, stderr)
	}
	assertNotExist(t, filepath.Join(wt1, "CLAUDE.local.md"))
	assertNotExist(t, filepath.Join(wt1, ".agents"))
	assertSymlinkTarget(t, filepath.Join(mainRepo, "CLAUDE.local.md"),
		filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "local\n")

	exData, err := os.ReadFile(excludePath)
	if err != nil || !strings.Contains(string(exData), excludeStartMarker) {
		t.Fatalf("clean --current stripped info/exclude while .dotfiles still exists")
	}

	// Delete .dotfiles and retargeted/deleted scenario: full clean still removes links and exclude block.
	if err := os.Remove(filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runTool(t, mainRepo, "clean")
	if code != 0 {
		t.Fatalf("clean after .dotfiles deleted exit = %d, stderr=%s", code, stderr)
	}
	assertNotExist(t, filepath.Join(mainRepo, "CLAUDE.local.md"))
	assertNotExist(t, filepath.Join(mainRepo, ".agents"))
	if _, err := os.Lstat(filepath.Join(mainRepo, "unowned-link")); err != nil {
		t.Fatalf("clean removed unowned symlink: %v", err)
	}
	exData, err = os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(exData), excludeStartMarker) {
		t.Fatalf("clean did not remove managed block from info/exclude:\n%s", string(exData))
	}
}

func TestMissingAndInvalidDotfilesAndNonRepo(t *testing.T) {
	root := t.TempDir()
	gitRepo := filepath.Join(root, "git-repo")
	jjRepo := filepath.Join(root, "jj-repo")
	nonRepo := filepath.Join(root, "non-repo")
	initGitRepo(t, gitRepo)
	initJJColocatedRepo(t, jjRepo)
	if err := os.MkdirAll(nonRepo, 0o755); err != nil {
		t.Fatal(err)
	}

	excludePath := filepath.Join(gitRepo, ".git", "info", "exclude")
	origExclude, _ := os.ReadFile(excludePath)

	// Missing .dotfiles in git and jj -> exit 0 silently without touching info/exclude
	code, stdout, stderr := runTool(t, gitRepo, "apply")
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("missing .dotfiles in git: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	afterExclude, _ := os.ReadFile(excludePath)
	if !bytes.Equal(origExclude, afterExclude) {
		t.Fatalf("missing .dotfiles modified info/exclude")
	}

	code, stdout, stderr = runTool(t, jjRepo, "apply")
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("missing .dotfiles in jj: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Outside any repo -> exit 1
	code, _, _ = runTool(t, nonRepo, "apply")
	if code != 1 {
		t.Fatalf("expected exit 1 outside repo, got %d", code)
	}

	// Dangling .dotfiles symlink -> exit 1
	if err := os.Symlink(filepath.Join(root, "missing-target"), filepath.Join(gitRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}
	code, _, _ = runTool(t, gitRepo, "apply")
	if code != 1 {
		t.Fatalf("expected exit 1 on dangling .dotfiles, got %d", code)
	}

	// Non-directory .dotfiles -> exit 1
	_ = os.Remove(filepath.Join(gitRepo, ".dotfiles"))
	writeTestFile(t, filepath.Join(gitRepo, ".dotfiles"), "regular file\n")
	code, _, _ = runTool(t, gitRepo, "apply")
	if code != 1 {
		t.Fatalf("expected exit 1 on non-dir .dotfiles, got %d", code)
	}
}

func TestFileDirSourceCollisionAndTransitions(t *testing.T) {
	t.Run("file vs dir source collision aborts", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		writeTestFile(t, filepath.Join(overlay, "dot-foo"), "file\n")
		writeTestFile(t, filepath.Join(overlay, ".foo", "bar.md"), "nested\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		code, _, stderr := runTool(t, repo, "apply")
		if code != 1 {
			t.Fatalf("expected exit 1 on file-vs-dir collision, got %d (stderr=%s)", code, stderr)
		}
		if !strings.Contains(stderr, "collision") {
			t.Fatalf("expected collision error, got: %s", stderr)
		}
		assertNotExist(t, filepath.Join(repo, ".foo"))
	})

	t.Run("file to dir and dir to file transitions succeed on first apply", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		writeTestFile(t, filepath.Join(overlay, "dot-foo"), "file\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runTool(t, repo, "apply"); code != 0 {
			t.Fatalf("initial apply failed (%d): %s", code, stderr)
		}

		// Transition dot-foo file -> dot-foo/bar.md directory.
		if err := os.Remove(filepath.Join(overlay, "dot-foo")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(overlay, "dot-foo", "bar.md"), "nested\n")
		if code, _, stderr := runTool(t, repo, "apply"); code != 0 {
			t.Fatalf("file->dir transition apply failed (%d): %s", code, stderr)
		}
		resolvedRepo, _ := evalSymlinksClean(repo)
		assertSymlinkTarget(t, filepath.Join(repo, ".foo", "bar.md"),
			filepath.Join(resolvedRepo, ".dotfiles", "dot-foo", "bar.md"), "nested\n")
		assertGitClean(t, repo)

		// Transition dot-foo/bar.md -> dot-foo file.
		if err := os.RemoveAll(filepath.Join(overlay, "dot-foo")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(overlay, "dot-foo"), "file again\n")
		if code, _, stderr := runTool(t, repo, "apply"); code != 0 {
			t.Fatalf("dir->file transition apply failed (%d): %s", code, stderr)
		}
		assertSymlinkTarget(t, filepath.Join(repo, ".foo"),
			filepath.Join(resolvedRepo, ".dotfiles", "dot-foo"), "file again\n")
		assertGitClean(t, repo)

		// Unrelated pre-existing empty dir is still a conflict (not treated as pruned).
		if err := os.MkdirAll(filepath.Join(repo, ".empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(overlay, "dot-empty"), "content\n")
		if code, _, _ := runTool(t, repo, "apply"); code != 2 {
			t.Fatalf("expected exit 2 on unrelated empty dir conflict, got %d", code)
		}
	})
}

func TestUnownedSymlinkedParentDirPreservedOnPruneAndClean(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	overlay := filepath.Join(root, "overlay")
	extDir := filepath.Join(root, "external-claude")
	initGitRepo(t, repo)

	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, filepath.Join(repo, ".claude")); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(overlay, "dot-claude", "local.md"), "local\n")
	if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	if code, _, stderr := runTool(t, repo, "apply"); code != 0 {
		t.Fatalf("apply failed (%d): %s", code, stderr)
	}
	if code, _, stderr := runTool(t, repo, "clean"); code != 0 {
		t.Fatalf("clean failed (%d): %s", code, stderr)
	}

	assertNotExist(t, filepath.Join(extDir, "local.md"))
	linfo, err := os.Lstat(filepath.Join(repo, ".claude"))
	if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unowned symlinked parent dir .claude was deleted or altered: err=%v", err)
	}
}

func TestJJNonColocatedAndMixedColocatedWithGitWorktree(t *testing.T) {
	t.Run("non-colocated pure git-backed jj repo", func(t *testing.T) {
		root := t.TempDir()
		mainRepo := filepath.Join(root, "jj-pure")
		ws1 := filepath.Join(root, "jj-pure-ws1")
		overlay := filepath.Join(root, "overlay")

		if err := os.MkdirAll(mainRepo, 0o755); err != nil {
			t.Fatal(err)
		}
		execVCS(t, mainRepo, "jj", "git", "init", "--no-colocate")
		execVCS(t, mainRepo, "jj", "config", "set", "--repo", "user.name", "Test User")
		execVCS(t, mainRepo, "jj", "config", "set", "--repo", "user.email", "test@example.com")
		writeTestFile(t, filepath.Join(mainRepo, "README.md"), "pure jj\n")
		execVCS(t, mainRepo, "jj", "commit", "-m", "initial")
		execVCS(t, mainRepo, "jj", "workspace", "add", ws1)

		writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "pure\n")
		if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		if code, _, stderr := runTool(t, ws1, "apply"); code != 0 {
			t.Fatalf("apply in non-colocated jj workspace failed (%d): %s", code, stderr)
		}
		resolvedMain, _ := evalSymlinksClean(mainRepo)
		assertSymlinkTarget(t, filepath.Join(mainRepo, "CLAUDE.local.md"),
			filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "pure\n")
		assertSymlinkTarget(t, filepath.Join(ws1, "CLAUDE.local.md"),
			filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "pure\n")
		assertJJClean(t, mainRepo)
		assertJJClean(t, ws1)
	})

	t.Run("mixed colocated jj and git worktree invoked from git worktree", func(t *testing.T) {
		root := t.TempDir()
		mainRepo := filepath.Join(root, "main")
		jjWS := filepath.Join(root, "jj-ws")
		gitWT := filepath.Join(root, "git-wt")
		overlay := filepath.Join(root, "overlay")
		initJJColocatedRepo(t, mainRepo)

		execVCS(t, mainRepo, "jj", "workspace", "add", jjWS)
		execVCS(t, mainRepo, "git", "worktree", "add", gitWT, "-b", "git-wt")

		writeTestFile(t, filepath.Join(overlay, "CLAUDE.local.md"), "mixed\n")
		if err := os.Symlink(overlay, filepath.Join(mainRepo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		// Invoke from the plain Git worktree (which has no .jj dir).
		if code, _, stderr := runTool(t, gitWT, "apply"); code != 0 {
			t.Fatalf("apply from git-wt failed (%d): %s", code, stderr)
		}

		resolvedMain, _ := evalSymlinksClean(mainRepo)
		assertSymlinkTarget(t, filepath.Join(mainRepo, "CLAUDE.local.md"),
			filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "mixed\n")
		assertSymlinkTarget(t, filepath.Join(jjWS, "CLAUDE.local.md"),
			filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "mixed\n")
		assertSymlinkTarget(t, filepath.Join(gitWT, "CLAUDE.local.md"),
			filepath.Join(resolvedMain, ".dotfiles", "CLAUDE.local.md"), "mixed\n")
		assertJJClean(t, mainRepo)
		assertJJClean(t, jjWS)
		assertGitClean(t, gitWT)
	})
}

func TestCurrentPruneExcludeRetentionCleanRetargetedAndStatusDrift(t *testing.T) {
	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wt1 := filepath.Join(root, "wt1")
	overlay1 := filepath.Join(root, "overlay1")
	overlay2 := filepath.Join(root, "overlay2")
	initGitRepo(t, mainRepo)
	execVCS(t, mainRepo, "git", "worktree", "add", wt1, "-b", "wt1")

	writeTestFile(t, filepath.Join(overlay1, "keep.md"), "keep\n")
	writeTestFile(t, filepath.Join(overlay1, "stale.md"), "stale\n")
	if err := os.Symlink(overlay1, filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runTool(t, mainRepo, "apply"); code != 0 {
		t.Fatalf("apply failed (%d): %s", code, stderr)
	}

	// Remove stale.md and run apply --current in mainRepo; wt1 still has stale.md so info/exclude must keep it.
	if err := os.Remove(filepath.Join(overlay1, "stale.md")); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runTool(t, mainRepo, "apply", "--current"); code != 0 {
		t.Fatalf("apply --current failed (%d): %s", code, stderr)
	}
	assertNotExist(t, filepath.Join(mainRepo, "stale.md"))
	resolvedMain, _ := evalSymlinksClean(mainRepo)
	staleTarget, err := os.Readlink(filepath.Join(wt1, "stale.md"))
	if err != nil || staleTarget != filepath.Join(resolvedMain, ".dotfiles", "stale.md") {
		t.Fatalf("expected wt1/stale.md symlink to remain after apply --current, got target=%q err=%v", staleTarget, err)
	}
	assertGitClean(t, wt1)

	// status --current in mainRepo is clean (exit 0), while repo-wide status reports drift (exit 1).
	if code, _, stderr := runTool(t, mainRepo, "status", "--current"); code != 0 {
		t.Fatalf("status --current exit = %d, stderr=%s", code, stderr)
	}
	if code, _, _ := runTool(t, mainRepo, "status"); code != 1 {
		t.Fatalf("expected repo-wide status exit 1 with stale link in wt1, got %d", code)
	}

	// Retarget .dotfiles to overlay2 (missing keep.md, adding dot-new -> .new); test status + actionUpdate + clean.
	writeTestFile(t, filepath.Join(overlay2, "keep.md"), "keep v2\n")
	if err := os.Remove(filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(overlay2, filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}

	// clean --dry-run leaves everything intact.
	if code, _, stderr := runTool(t, mainRepo, "clean", "--dry-run"); code != 0 {
		t.Fatalf("clean --dry-run failed (%d): %s", code, stderr)
	}
	assertSymlinkTarget(t, filepath.Join(mainRepo, "keep.md"),
		filepath.Join(resolvedMain, ".dotfiles", "keep.md"), "keep v2\n")

	// Delete .dotfiles and run clean --current: removes exclude block since .dotfiles is gone.
	if err := os.Remove(filepath.Join(mainRepo, ".dotfiles")); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runTool(t, mainRepo, "clean", "--current"); code != 0 {
		t.Fatalf("clean --current after .dotfiles deleted failed (%d): %s", code, stderr)
	}
	excludePath := filepath.Join(mainRepo, ".git", "info", "exclude")
	exData, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(exData), excludeStartMarker) {
		t.Fatalf("expected clean --current to remove exclude block when .dotfiles missing:\n%s", string(exData))
	}
}

func TestEdgeConflictsSpecialCharsAndCLIValidation(t *testing.T) {
	t.Run("unowned symlink, ancestor conflict, owned symlink update", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "repo")
		overlay := filepath.Join(root, "overlay")
		initGitRepo(t, repo)

		// Unowned symlink at unowned.md and regular file blocking ancestor/sub.md.
		if err := os.Symlink("/tmp/other", filepath.Join(repo, "unowned.md")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(repo, "ancestor"), "blocking file\n")
		// Owned symlink pointing to wrong file inside .dotfiles (triggers actionUpdate).
		resolvedRepo, _ := evalSymlinksClean(repo)
		if err := os.Symlink(filepath.Join(resolvedRepo, ".dotfiles", "old-target.md"), filepath.Join(repo, "update.md")); err != nil {
			t.Fatal(err)
		}

		writeTestFile(t, filepath.Join(overlay, "unowned.md"), "overlay unowned\n")
		writeTestFile(t, filepath.Join(overlay, "ancestor", "sub.md"), "sub\n")
		writeTestFile(t, filepath.Join(overlay, "update.md"), "updated\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		// status reports outdated + conflicts (exit 1).
		if code, _, _ := runTool(t, repo, "status"); code != 1 {
			t.Fatalf("expected status exit 1, got %d", code)
		}

		// Without --force: unowned.md and ancestor/sub.md conflict (exit 2), update.md is updated.
		if code, _, _ := runTool(t, repo, "apply"); code != 2 {
			t.Fatalf("expected apply exit 2, got %d", code)
		}
		assertSymlinkTarget(t, filepath.Join(repo, "update.md"),
			filepath.Join(resolvedRepo, ".dotfiles", "update.md"), "updated\n")

		// Remove ancestor conflict; --force replaces unowned symlink cleanly (exit 0).
		_ = os.Remove(filepath.Join(overlay, "ancestor", "sub.md"))
		if code, _, stderr := runTool(t, repo, "apply", "--force"); code != 0 {
			t.Fatalf("expected apply --force exit 0, got %d: %s", code, stderr)
		}
		assertSymlinkTarget(t, filepath.Join(repo, "unowned.md"),
			filepath.Join(resolvedRepo, ".dotfiles", "unowned.md"), "overlay unowned\n")
	})

	t.Run("backslash gitignore round-trip and jj special char conflict", func(t *testing.T) {
		root := t.TempDir()
		repo := filepath.Join(root, "jj-special")
		overlay := filepath.Join(root, "overlay")
		initJJColocatedRepo(t, repo)

		// Track a file with quotes/spaces in jj to verify fileset escaping.
		specialTracked := `quoted "file".txt`
		writeTestFile(t, filepath.Join(repo, specialTracked), "tracked\n")
		execVCS(t, repo, "jj", "commit", "-m", "track quoted file")

		backslashFile := `back\slash.txt`
		writeTestFile(t, filepath.Join(overlay, specialTracked), "overlay\n")
		writeTestFile(t, filepath.Join(overlay, backslashFile), "backslash\n")
		if err := os.Symlink(overlay, filepath.Join(repo, ".dotfiles")); err != nil {
			t.Fatal(err)
		}

		if code, _, _ := runTool(t, repo, "apply", "--force"); code != 2 {
			t.Fatalf("expected exit 2 on jj special tracked conflict, got %d", code)
		}
		resolvedRepo, _ := evalSymlinksClean(repo)
		assertSymlinkTarget(t, filepath.Join(repo, backslashFile),
			filepath.Join(resolvedRepo, ".dotfiles", backslashFile), "backslash\n")
		assertJJClean(t, repo)

		// Remove backslash file and verify clean round-trip prune.
		if err := os.Remove(filepath.Join(overlay, backslashFile)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(overlay, specialTracked)); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runTool(t, repo, "apply"); code != 0 {
			t.Fatalf("prune backslash failed (%d): %s", code, stderr)
		}
		assertNotExist(t, filepath.Join(repo, backslashFile))
		assertJJClean(t, repo)
	})

	t.Run("CLI flag validation and double dash", func(t *testing.T) {
		root := t.TempDir()
		statusDir := filepath.Join(root, "status")
		initGitRepo(t, statusDir)

		if code, _, _ := runTool(t, root, "status", "--dry-run"); code != 1 {
			t.Fatalf("expected exit 1 for status --dry-run, got %d", code)
		}
		if code, _, _ := runTool(t, root, "clean", "--force"); code != 1 {
			t.Fatalf("expected exit 1 for clean --force, got %d", code)
		}
		if code, _, _ := runTool(t, root, "--bogus"); code != 1 {
			t.Fatalf("expected exit 1 for unknown flag, got %d", code)
		}
		// `-- status` treats "status" as TARGET_DIR for apply, not the status subcommand.
		if code, _, stderr := runTool(t, root, "--", "status"); code != 0 {
			t.Fatalf("expected exit 0 for `-- status` apply on dir named status, got %d: %s", code, stderr)
		}
	})
}
