package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Workspace represents a live Git worktree or Jujutsu workspace.
type Workspace struct {
	Root string
	VCS  string // "jj" or "git"
}

// RepoInfo describes the discovered repository topology and live workspaces.
type RepoInfo struct {
	CurrentRoot  string
	MainRoot     string
	GitCommonDir string
	Workspaces   []Workspace
}

func runCmd(dir, name string, args ...string) (string, string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func evalSymlinksClean(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// discoverRepo locates the repository containing targetDir (checking jj first,
// then git) and enumerates live workspaces unless currentOnly is true.
func discoverRepo(targetDir string, currentOnly bool, stderr io.Writer) (*RepoInfo, error) {
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, fmt.Errorf("resolve target directory: %w", err)
	}
	resolvedDir, err := evalSymlinksClean(absDir)
	if err != nil {
		return nil, fmt.Errorf("resolve target directory %q: %w", targetDir, err)
	}
	info, err := os.Stat(resolvedDir)
	if err != nil {
		return nil, fmt.Errorf("stat target directory %q: %w", targetDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("target %q is not a directory", targetDir)
	}

	if jjRoot, found := findJJRoot(resolvedDir); found {
		return discoverJJ(jjRoot, currentOnly, stderr)
	}
	return discoverGit(resolvedDir, currentOnly, stderr)
}

func findJJRoot(startDir string) (string, bool) {
	dir := startDir
	for {
		st, err := os.Stat(filepath.Join(dir, ".jj"))
		if err == nil && st.IsDir() {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func discoverJJ(wsRoot string, currentOnly bool, stderr io.Writer) (*RepoInfo, error) {
	currentRoot, err := evalSymlinksClean(wsRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve jj workspace root: %w", err)
	}

	jjRepoPath := filepath.Join(currentRoot, ".jj", "repo")
	repoStat, err := os.Stat(jjRepoPath)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", jjRepoPath, err)
	}

	var mainRoot string
	if repoStat.IsDir() {
		mainRoot = currentRoot
	} else {
		raw, err := os.ReadFile(jjRepoPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", jjRepoPath, err)
		}
		relOrAbs := strings.TrimSpace(string(raw))
		if !filepath.IsAbs(relOrAbs) {
			relOrAbs = filepath.Join(currentRoot, ".jj", relOrAbs)
		}
		repoDir, err := evalSymlinksClean(relOrAbs)
		if err != nil {
			return nil, fmt.Errorf("resolve main jj repo %q: %w", relOrAbs, err)
		}
		mainRoot = filepath.Dir(filepath.Dir(repoDir))
	}

	gitRootOut, gitRootErr, err := runCmd(currentRoot, "jj", "git", "root", "--ignore-working-copy")
	if err != nil {
		msg := strings.TrimSpace(gitRootErr)
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("jj git root failed (non-git backend?): %s", msg)
	}
	gitCommonDir, err := evalSymlinksClean(strings.TrimSpace(gitRootOut))
	if err != nil {
		return nil, fmt.Errorf("resolve git common dir: %w", err)
	}

	seen := make(map[string]int) // resolved root -> index in workspaces
	var workspaces []Workspace
	addWorkspace := func(root, vcs string) {
		if idx, ok := seen[root]; ok {
			// Preserve "jj" if already registered as jj.
			if workspaces[idx].VCS != "jj" && vcs == "jj" {
				workspaces[idx].VCS = "jj"
			}
			return
		}
		seen[root] = len(workspaces)
		workspaces = append(workspaces, Workspace{Root: root, VCS: vcs})
	}

	if !currentOnly {
		jjWorkspaces, err := listJJWorkspaces(currentRoot, stderr)
		if err != nil {
			return nil, err
		}
		for _, root := range jjWorkspaces {
			addWorkspace(root, "jj")
		}

		// Enumerate colocated Git worktrees as well.
		if _, err := os.Stat(filepath.Join(mainRoot, ".git")); err == nil {
			gitWorktrees, err := listGitWorktrees(gitCommonDir)
			if err == nil {
				for _, wtRoot := range gitWorktrees {
					vcs := "git"
					if st, err := os.Stat(filepath.Join(wtRoot, ".jj")); err == nil && st.IsDir() {
						vcs = "jj"
					}
					addWorkspace(wtRoot, vcs)
				}
			}
		}
	}

	addWorkspace(currentRoot, "jj")

	return &RepoInfo{
		CurrentRoot:  currentRoot,
		MainRoot:     mainRoot,
		GitCommonDir: gitCommonDir,
		Workspaces:   workspaces,
	}, nil
}

func listJJWorkspaces(repoDir string, stderr io.Writer) ([]string, error) {
	wsOut, wsErr, err := runCmd(
		repoDir,
		"jj", "workspace", "list", "--ignore-working-copy",
		"-T", `name ++ "\t" ++ root ++ "\n"`,
	)
	if err != nil {
		msg := strings.TrimSpace(wsErr)
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("jj workspace list failed: %s", msg)
	}
	var roots []string
	for _, rawLine := range strings.Split(strings.TrimSuffix(wsOut, "\n"), "\n") {
		if rawLine == "" {
			continue
		}
		line := strings.TrimSuffix(rawLine, "\r")
		name, rootStr, ok := strings.Cut(line, "\t")
		if !ok || rootStr == "" {
			fmt.Fprintf(stderr, "dotlink: warning: skipping jj workspace %q with empty root\n", name)
			continue
		}
		st, err := os.Stat(rootStr)
		if err != nil || !st.IsDir() {
			continue
		}
		resolved, err := evalSymlinksClean(rootStr)
		if err != nil {
			continue
		}
		roots = append(roots, resolved)
	}
	return roots, nil
}

func discoverGit(targetDir string, currentOnly bool, stderr io.Writer) (*RepoInfo, error) {
	out, errOut, err := runCmd(
		targetDir,
		"git", "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--git-common-dir", "--is-bare-repository",
	)
	if err != nil {
		msg := strings.TrimSpace(errOut)
		if msg == "" {
			return nil, errors.New("not inside a git or jj repository")
		}
		return nil, fmt.Errorf("not inside a git or jj repository (%s)", msg)
	}

	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	if len(lines) < 3 {
		return nil, fmt.Errorf("unexpected git rev-parse output: %q", out)
	}
	currentRoot, err := evalSymlinksClean(strings.TrimSuffix(lines[0], "\r"))
	if err != nil {
		return nil, fmt.Errorf("resolve git toplevel: %w", err)
	}
	gitCommonDir, err := evalSymlinksClean(strings.TrimSuffix(lines[1], "\r"))
	if err != nil {
		return nil, fmt.Errorf("resolve git common dir: %w", err)
	}
	isBare := strings.TrimSpace(lines[2])

	var mainRoot string
	if filepath.Base(gitCommonDir) == ".git" && isBare != "true" {
		mainRoot = filepath.Dir(gitCommonDir)
	} else {
		mainRoot = gitCommonDir
	}

	seen := make(map[string]int)
	var workspaces []Workspace
	addWorkspace := func(root, vcs string) {
		if idx, ok := seen[root]; ok {
			if workspaces[idx].VCS != "jj" && vcs == "jj" {
				workspaces[idx].VCS = "jj"
			}
			return
		}
		seen[root] = len(workspaces)
		workspaces = append(workspaces, Workspace{Root: root, VCS: vcs})
	}

	if !currentOnly {
		gitWorktrees, err := listGitWorktrees(gitCommonDir)
		if err != nil {
			return nil, err
		}
		for _, wtRoot := range gitWorktrees {
			vcs := "git"
			if st, err := os.Stat(filepath.Join(wtRoot, ".jj")); err == nil && st.IsDir() {
				vcs = "jj"
			}
			addWorkspace(wtRoot, vcs)
		}

		// If this Git repo is colocated with jj, include jj workspaces too so
		// running from a plain Git worktree never leaves jj workspaces out of sync.
		if st, err := os.Stat(filepath.Join(mainRoot, ".jj")); err == nil && st.IsDir() {
			jjWorkspaces, err := listJJWorkspaces(mainRoot, stderr)
			if err != nil {
				fmt.Fprintf(stderr, "dotlink: warning: %v\n", err)
			} else {
				for _, jjRoot := range jjWorkspaces {
					addWorkspace(jjRoot, "jj")
				}
			}
		}
	}
	addWorkspace(currentRoot, "git")

	return &RepoInfo{
		CurrentRoot:  currentRoot,
		MainRoot:     mainRoot,
		GitCommonDir: gitCommonDir,
		Workspaces:   workspaces,
	}, nil
}

func listGitWorktrees(gitCommonDir string) ([]string, error) {
	out, errOut, err := runCmd(gitCommonDir, "git", "--git-dir="+gitCommonDir, "worktree", "list", "--porcelain")
	if err != nil {
		msg := strings.TrimSpace(errOut)
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git worktree list failed: %s", msg)
	}

	var result []string
	var curPath string
	var isBare bool
	flush := func() {
		if curPath != "" && !isBare {
			if st, err := os.Stat(curPath); err == nil && st.IsDir() {
				if resolved, err := evalSymlinksClean(curPath); err == nil {
					result = append(result, resolved)
				}
			}
		}
		curPath = ""
		isBare = false
	}

	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			flush()
			continue
		}
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			curPath = p
		} else if line == "bare" {
			isBare = true
		}
	}
	flush()
	return result, nil
}

// trackedFiles checks which of the given slash-normalized relative paths are
// tracked in ws.
func trackedFiles(ws Workspace, relPaths []string) (map[string]bool, error) {
	tracked := make(map[string]bool)
	if len(relPaths) == 0 {
		return tracked, nil
	}

	const batchSize = 500
	for i := 0; i < len(relPaths); i += batchSize {
		end := i + batchSize
		if end > len(relPaths) {
			end = len(relPaths)
		}
		batch := relPaths[i:end]

		switch ws.VCS {
		case "jj":
			args := make([]string, 0, len(batch)+4)
			args = append(args, "file", "list", "--ignore-working-copy", "--")
			for _, p := range batch {
				args = append(args, formatJJFilePattern(p))
			}
			out, errOut, err := runCmd(ws.Root, "jj", args...)
			if err != nil {
				msg := strings.TrimSpace(errOut)
				if msg == "" {
					msg = err.Error()
				}
				return nil, fmt.Errorf("jj file list in %s: %s", ws.Root, msg)
			}
			for _, rawLine := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
				line := strings.TrimSuffix(rawLine, "\r")
				if line != "" {
					tracked[line] = true
				}
			}
		case "git":
			args := make([]string, 0, len(batch)+4)
			args = append(args, "--literal-pathspecs", "ls-files", "-z", "--")
			args = append(args, batch...)
			out, errOut, err := runCmd(ws.Root, "git", args...)
			if err != nil {
				msg := strings.TrimSpace(errOut)
				if msg == "" {
					msg = err.Error()
				}
				return nil, fmt.Errorf("git ls-files in %s: %s", ws.Root, msg)
			}
			for _, part := range strings.Split(out, "\x00") {
				if part != "" {
					tracked[part] = true
				}
			}
		default:
			return nil, fmt.Errorf("unknown VCS %q", ws.VCS)
		}
	}
	return tracked, nil
}

func formatJJFilePattern(relPath string) string {
	var b strings.Builder
	b.Grow(len(relPath) + 7)
	b.WriteString(`file:"`)
	for i := 0; i < len(relPath); i++ {
		switch relPath[i] {
		case '\\', '"':
			b.WriteByte('\\')
		}
		b.WriteByte(relPath[i])
	}
	b.WriteByte('"')
	return b.String()
}
