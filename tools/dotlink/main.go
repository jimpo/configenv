package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type cliOptions struct {
	subcommand string
	targetDir  string
	current    bool
	dryRun     bool
	force      bool
	quiet      bool
	help       bool
}

type linkAction int

const (
	actionKeep linkAction = iota
	actionCreate
	actionUpdate
	actionReplace
)

type conflictKind string

const (
	conflictTracked   conflictKind = "tracked"
	conflictAncestor  conflictKind = "path-conflict"
	conflictUntracked conflictKind = "untracked"
)

type plannedLink struct {
	relPath string
	dest    string
	target  string
	action  linkAction
}

type linkConflict struct {
	relPath string
	kind    conflictKind
	detail  string
}

type workspacePlan struct {
	ws         Workspace
	skipped    bool
	skipReason string
	links      []plannedLink
	prunePaths []string
	conflicts  []linkConflict
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseCLI(args)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}
	if opts.help {
		printUsage(stdout)
		return 0
	}

	switch opts.subcommand {
	case "apply":
		return runApply(opts, stdout, stderr)
	case "status":
		return runStatus(opts, stdout, stderr)
	case "clean":
		return runClean(opts, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "dotlink: unknown subcommand %q\n", opts.subcommand)
		return 1
	}
}

func parseCLI(args []string) (cliOptions, error) {
	opts := cliOptions{
		subcommand: "apply",
		targetDir:  ".",
	}

	var positionals []string
	firstPosFromAfterDash := false
	afterDoubleDash := false
	for _, arg := range args {
		if !afterDoubleDash && arg == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && strings.HasPrefix(arg, "-") && arg != "-" {
			switch arg {
			case "--current":
				opts.current = true
			case "--dry-run", "-n":
				opts.dryRun = true
			case "--force", "-f":
				opts.force = true
			case "--quiet", "-q":
				opts.quiet = true
			case "--help", "-h":
				opts.help = true
			default:
				return opts, fmt.Errorf("unknown flag %q", arg)
			}
			continue
		}
		if len(positionals) == 0 && afterDoubleDash {
			firstPosFromAfterDash = true
		}
		positionals = append(positionals, arg)
	}

	if opts.help {
		return opts, nil
	}

	if len(positionals) > 0 && !firstPosFromAfterDash {
		switch positionals[0] {
		case "apply", "status", "clean":
			opts.subcommand = positionals[0]
			positionals = positionals[1:]
		}
	}

	if len(positionals) == 1 {
		opts.targetDir = positionals[0]
	} else if len(positionals) > 1 {
		return opts, fmt.Errorf("unexpected extra arguments: %v", positionals[1:])
	}

	switch opts.subcommand {
	case "status":
		if opts.dryRun {
			return opts, errors.New("--dry-run is not supported for status")
		}
		if opts.force {
			return opts, errors.New("--force is not supported for status")
		}
	case "clean":
		if opts.force {
			return opts, errors.New("--force is not supported for clean")
		}
	}

	return opts, nil
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  dotlink [apply] [TARGET_DIR] [--current] [--dry-run] [--force] [--quiet]
  dotlink status  [TARGET_DIR] [--current] [--quiet]
  dotlink clean   [TARGET_DIR] [--current] [--dry-run] [--quiet]

Flags:
  --current      Restrict operation to the workspace containing TARGET_DIR
  -n, --dry-run  Print planned actions without modifying any files
  -f, --force    Overwrite existing untracked files/symlinks (never tracked files)
  -q, --quiet    Suppress informational output
  -h, --help     Show this help message
`)
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func computeStale(managedPaths []string, desired map[string]string) []string {
	var stale []string
	for _, rel := range managedPaths {
		if rel == ".dotfiles" {
			continue
		}
		if _, ok := desired[rel]; !ok {
			stale = append(stale, rel)
		}
	}
	sort.Strings(stale)
	return stale
}

func planWorkspace(
	ws Workspace,
	desired map[string]string,
	desiredKeys []string,
	stale []string,
	mainRoot string,
	resolvedDotfiles string,
	force bool,
) workspacePlan {
	plan := workspacePlan{ws: ws}

	var tracked map[string]bool
	if len(desiredKeys) > 0 {
		var err error
		tracked, err = trackedFiles(ws, desiredKeys)
		if err != nil {
			plan.skipped = true
			plan.skipReason = err.Error()
			return plan
		}
	}

	pruneSet := make(map[string]bool)
	for _, rel := range stale {
		p := filepath.Join(ws.Root, filepath.FromSlash(rel))
		linfo, err := os.Lstat(p)
		if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if isOwned(p, mainRoot, resolvedDotfiles) {
			plan.prunePaths = append(plan.prunePaths, p)
			pruneSet[p] = true
		}
	}

	for _, rel := range desiredKeys {
		target := desired[rel]
		dest := filepath.Join(ws.Root, filepath.FromSlash(rel))

		if tracked[rel] {
			plan.conflicts = append(plan.conflicts, linkConflict{
				relPath: rel,
				kind:    conflictTracked,
				detail:  "file is tracked by " + ws.VCS,
			})
			continue
		}

		if ancConflict := checkAncestorConflict(ws.Root, rel, pruneSet); ancConflict != "" {
			plan.conflicts = append(plan.conflicts, linkConflict{
				relPath: rel,
				kind:    conflictAncestor,
				detail:  fmt.Sprintf("ancestor %q exists and is not a directory", ancConflict),
			})
			continue
		}

		// If an ancestor is a stale owned symlink that Step 3 will unlink,
		// dest will be created in a fresh directory in Step 5.
		if hasPrunedAncestor(ws.Root, rel, pruneSet) {
			plan.links = append(plan.links, plannedLink{
				relPath: rel,
				dest:    dest,
				target:  target,
				action:  actionCreate,
			})
			continue
		}

		linfo, err := os.Lstat(dest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				plan.links = append(plan.links, plannedLink{
					relPath: rel,
					dest:    dest,
					target:  target,
					action:  actionCreate,
				})
				continue
			}
			plan.conflicts = append(plan.conflicts, linkConflict{
				relPath: rel,
				kind:    conflictUntracked,
				detail:  err.Error(),
			})
			continue
		}

		if linfo.Mode()&os.ModeSymlink != 0 {
			if isOwned(dest, mainRoot, resolvedDotfiles) {
				curTarget, rerr := os.Readlink(dest)
				if rerr == nil && curTarget == target {
					plan.links = append(plan.links, plannedLink{
						relPath: rel,
						dest:    dest,
						target:  target,
						action:  actionKeep,
					})
				} else {
					plan.links = append(plan.links, plannedLink{
						relPath: rel,
						dest:    dest,
						target:  target,
						action:  actionUpdate,
					})
				}
				continue
			}
			if force {
				plan.links = append(plan.links, plannedLink{
					relPath: rel,
					dest:    dest,
					target:  target,
					action:  actionReplace,
				})
			} else {
				plan.conflicts = append(plan.conflicts, linkConflict{
					relPath: rel,
					kind:    conflictUntracked,
					detail:  "unowned symlink exists (use --force to replace)",
				})
			}
			continue
		}

		if linfo.IsDir() {
			if willBePrunedEmpty(dest, pruneSet) {
				plan.links = append(plan.links, plannedLink{
					relPath: rel,
					dest:    dest,
					target:  target,
					action:  actionCreate,
				})
				continue
			}
			plan.conflicts = append(plan.conflicts, linkConflict{
				relPath: rel,
				kind:    conflictUntracked,
				detail:  "directory exists at destination",
			})
			continue
		}

		if force {
			plan.links = append(plan.links, plannedLink{
				relPath: rel,
				dest:    dest,
				target:  target,
				action:  actionReplace,
			})
		} else {
			plan.conflicts = append(plan.conflicts, linkConflict{
				relPath: rel,
				kind:    conflictUntracked,
				detail:  "untracked file exists (use --force to replace)",
			})
		}
	}

	return plan
}

func checkAncestorConflict(wsRoot, relPath string, pruneSet map[string]bool) string {
	parts := strings.Split(relPath, "/")
	if len(parts) <= 1 {
		return ""
	}
	cur := wsRoot
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		if pruneSet[cur] {
			return ""
		}
		if _, lerr := os.Lstat(cur); lerr == nil {
			st, serr := os.Stat(cur)
			if serr != nil || !st.IsDir() {
				return strings.Join(parts[:i+1], "/")
			}
		}
	}
	return ""
}

func hasPrunedAncestor(wsRoot, relPath string, pruneSet map[string]bool) bool {
	parts := strings.Split(relPath, "/")
	if len(parts) <= 1 {
		return false
	}
	cur := wsRoot
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		if pruneSet[cur] {
			return true
		}
	}
	return false
}

func willBePrunedEmpty(dirPath string, pruneSet map[string]bool) bool {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return false
	}
	foundPruned := false
	for _, entry := range entries {
		child := filepath.Join(dirPath, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			if !pruneSet[child] {
				return false
			}
			foundPruned = true
			continue
		}
		if entry.IsDir() {
			if !willBePrunedEmpty(child, pruneSet) {
				return false
			}
			foundPruned = true
			continue
		}
		return false
	}
	return foundPruned
}

func runApply(opts cliOptions, stdout, stderr io.Writer) int {
	repo, err := discoverRepo(opts.targetDir, opts.current, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	exists, resolvedDotfiles, err := inspectDotfiles(repo.MainRoot)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}
	if !exists {
		return 0
	}

	desired, err := discoverOverlay(repo.MainRoot, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}
	desiredKeys := sortedMapKeys(desired)

	if !opts.dryRun {
		unlock, err := acquireLock(repo.GitCommonDir)
		if err != nil {
			fmt.Fprintf(stderr, "dotlink: %v\n", err)
			return 1
		}
		defer unlock()
	}

	exState, err := readExcludeState(repo.GitCommonDir)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	stale := computeStale(exState.managedPaths, desired)

	plans := make([]workspacePlan, 0, len(repo.Workspaces))
	hasConflicts := false
	anySkipped := false
	syncedWorkspaces := 0
	for _, ws := range repo.Workspaces {
		plan := planWorkspace(ws, desired, desiredKeys, stale, repo.MainRoot, resolvedDotfiles, opts.force)
		if plan.skipped {
			hasConflicts = true
			anySkipped = true
			fmt.Fprintf(stderr, "dotlink: warning: skipping workspace %s: %s\n", ws.Root, plan.skipReason)
		} else {
			syncedWorkspaces++
			if len(plan.conflicts) > 0 {
				hasConflicts = true
			}
		}
		plans = append(plans, plan)
	}

	excludePaths := make([]string, 0, len(desiredKeys)+1+len(exState.managedPaths))
	excludePaths = append(excludePaths, ".dotfiles")
	excludePaths = append(excludePaths, desiredKeys...)
	if opts.current || anySkipped {
		excludePaths = append(excludePaths, exState.managedPaths...)
	}
	newExcludeBytes, err := renderExcludeWithManaged(exState, excludePaths)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	if opts.dryRun {
		printApplyDryRun(stdout, stderr, opts.quiet, plans, exState, newExcludeBytes)
		if hasConflicts {
			return 2
		}
		return 0
	}

	// Step 3: Prune stale symlinks across all workspaces BEFORE shrinking info/exclude.
	prunedCount := 0
	for _, plan := range plans {
		if plan.skipped {
			continue
		}
		for _, p := range plan.prunePaths {
			if err := unlinkAndPruneDirs(p, plan.ws.Root); err != nil {
				fmt.Fprintf(stderr, "dotlink: %v\n", err)
				return 1
			}
			prunedCount++
		}
	}

	// Step 4: Update info/exclude atomically BEFORE creating new symlinks.
	excludeChanged, err := writeExcludeAtomically(exState, newExcludeBytes)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	// Step 5: Create / update desired symlinks across all workspaces.
	linkedCount := 0
	for _, plan := range plans {
		if plan.skipped {
			continue
		}
		for _, l := range plan.links {
			if l.action == actionKeep {
				continue
			}
			if err := atomicSymlink(l.target, l.dest); err != nil {
				fmt.Fprintf(stderr, "dotlink: link %s -> %s: %v\n", l.dest, l.target, err)
				return 1
			}
			linkedCount++
		}
		for _, c := range plan.conflicts {
			fmt.Fprintf(stderr, "dotlink: conflict in %s: %s (%s): %s\n", plan.ws.Root, c.relPath, c.kind, c.detail)
		}
	}

	if !opts.quiet {
		fmt.Fprintf(stdout, "dotlink: synced %d workspace(s) (%d linked, %d pruned, exclude updated=%v)\n",
			syncedWorkspaces, linkedCount, prunedCount, excludeChanged)
	}

	if hasConflicts {
		return 2
	}
	return 0
}

func printApplyDryRun(stdout, stderr io.Writer, quiet bool, plans []workspacePlan, exState *excludeState, newExcludeBytes []byte) {
	for _, plan := range plans {
		if plan.skipped {
			continue
		}
		if !quiet {
			for _, p := range plan.prunePaths {
				fmt.Fprintf(stdout, "[dry-run] prune %s\n", p)
			}
			for _, l := range plan.links {
				switch l.action {
				case actionCreate:
					fmt.Fprintf(stdout, "[dry-run] link %s -> %s\n", l.dest, l.target)
				case actionUpdate:
					fmt.Fprintf(stdout, "[dry-run] update %s -> %s\n", l.dest, l.target)
				case actionReplace:
					fmt.Fprintf(stdout, "[dry-run] replace %s -> %s\n", l.dest, l.target)
				}
			}
		}
		for _, c := range plan.conflicts {
			fmt.Fprintf(stderr, "[dry-run] conflict in %s: %s (%s): %s\n", plan.ws.Root, c.relPath, c.kind, c.detail)
		}
	}
	if !quiet && (!exState.existed || string(exState.raw) != string(newExcludeBytes)) {
		fmt.Fprintf(stdout, "[dry-run] update %s\n", exState.path)
	}
}

func runStatus(opts cliOptions, stdout, stderr io.Writer) int {
	repo, err := discoverRepo(opts.targetDir, opts.current, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	exists, resolvedDotfiles, err := inspectDotfiles(repo.MainRoot)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	desired := make(map[string]string)
	if exists {
		desired, err = discoverOverlay(repo.MainRoot, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "dotlink: %v\n", err)
			return 1
		}
	}
	desiredKeys := sortedMapKeys(desired)

	exState, err := readExcludeState(repo.GitCommonDir)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	if !exists && !exState.hasBlock {
		if !opts.quiet {
			fmt.Fprintln(stdout, "dotlink: no .dotfiles overlay configured")
		}
		return 0
	}

	stale := computeStale(exState.managedPaths, desired)

	excludeInSync := isExcludeInSync(exState, exists, desiredKeys, opts.current)
	drift := !excludeInSync

	for _, ws := range repo.Workspaces {
		plan := planWorkspace(ws, desired, desiredKeys, stale, repo.MainRoot, resolvedDotfiles, false)
		if plan.skipped {
			drift = true
			fmt.Fprintf(stderr, "dotlink: warning: skipping workspace %s: %s\n", ws.Root, plan.skipReason)
			continue
		}

		var synced, missing, outdated int
		for _, l := range plan.links {
			switch l.action {
			case actionKeep:
				synced++
			case actionCreate:
				missing++
			case actionUpdate:
				outdated++
			}
		}
		if missing > 0 || outdated > 0 || len(plan.prunePaths) > 0 || len(plan.conflicts) > 0 {
			drift = true
		}

		if !opts.quiet {
			fmt.Fprintf(stdout, "workspace %s (%s): synced=%d missing=%d outdated=%d stale=%d conflicts=%d\n",
				ws.Root, ws.VCS, synced, missing, outdated, len(plan.prunePaths), len(plan.conflicts))
			for _, l := range plan.links {
				if l.action == actionCreate {
					fmt.Fprintf(stdout, "  missing: %s\n", l.relPath)
				} else if l.action == actionUpdate {
					fmt.Fprintf(stdout, "  outdated: %s\n", l.relPath)
				}
			}
			for _, p := range plan.prunePaths {
				if rel, rerr := filepath.Rel(ws.Root, p); rerr == nil {
					fmt.Fprintf(stdout, "  stale: %s\n", filepath.ToSlash(rel))
				}
			}
			for _, c := range plan.conflicts {
				fmt.Fprintf(stdout, "  conflict: %s (%s: %s)\n", c.relPath, c.kind, c.detail)
			}
		}
	}

	if !opts.quiet {
		if excludeInSync {
			fmt.Fprintf(stdout, "exclude %s: in sync\n", exState.path)
		} else {
			fmt.Fprintf(stdout, "exclude %s: out of sync\n", exState.path)
		}
	}

	if drift {
		return 1
	}
	return 0
}

func isExcludeInSync(exState *excludeState, dotfilesExists bool, desiredKeys []string, currentOnly bool) bool {
	if !dotfilesExists {
		return !exState.hasBlock
	}
	if !exState.hasBlock {
		return false
	}
	expected := make(map[string]bool, len(desiredKeys)+1)
	expected[".dotfiles"] = true
	for _, k := range desiredKeys {
		expected[k] = true
	}
	for k := range expected {
		if !exState.managedSet[k] {
			return false
		}
	}
	if !currentOnly && len(exState.managedSet) != len(expected) {
		return false
	}
	return true
}

func runClean(opts cliOptions, stdout, stderr io.Writer) int {
	repo, err := discoverRepo(opts.targetDir, opts.current, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}

	dotfilesAnchor := filepath.Join(repo.MainRoot, ".dotfiles")
	_, lerr := os.Lstat(dotfilesAnchor)
	dotfilesExists := lerr == nil
	resolvedDotfiles, _ := evalSymlinksClean(dotfilesAnchor)

	if !opts.dryRun {
		unlock, err := acquireLock(repo.GitCommonDir)
		if err != nil {
			fmt.Fprintf(stderr, "dotlink: %v\n", err)
			return 1
		}
		defer unlock()
	}

	exState, err := readExcludeState(repo.GitCommonDir)
	if err != nil {
		fmt.Fprintf(stderr, "dotlink: %v\n", err)
		return 1
	}
	if !exState.hasBlock {
		if !opts.quiet {
			fmt.Fprintln(stdout, "dotlink: nothing to clean")
		}
		return 0
	}

	unlinked := 0
	for _, ws := range repo.Workspaces {
		for _, rel := range exState.managedPaths {
			if rel == ".dotfiles" {
				continue
			}
			p := filepath.Join(ws.Root, filepath.FromSlash(rel))
			linfo, err := os.Lstat(p)
			if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if !isOwned(p, repo.MainRoot, resolvedDotfiles) {
				continue
			}
			if opts.dryRun {
				if !opts.quiet {
					fmt.Fprintf(stdout, "[dry-run] unlink %s\n", p)
				}
				unlinked++
				continue
			}
			if err := unlinkAndPruneDirs(p, ws.Root); err != nil {
				fmt.Fprintf(stderr, "dotlink: %v\n", err)
				return 1
			}
			unlinked++
		}
	}

	removeExcludeBlock := !opts.current || !dotfilesExists
	excludeChanged := false
	if removeExcludeBlock {
		newBytes := renderExcludeWithoutManaged(exState)
		if opts.dryRun {
			if !opts.quiet && string(newBytes) != string(exState.raw) {
				fmt.Fprintf(stdout, "[dry-run] remove dotlink block from %s\n", exState.path)
			}
		} else {
			var err error
			excludeChanged, err = writeExcludeAtomically(exState, newBytes)
			if err != nil {
				fmt.Fprintf(stderr, "dotlink: %v\n", err)
				return 1
			}
		}
	}

	if !opts.quiet && !opts.dryRun {
		fmt.Fprintf(stdout, "dotlink: cleaned %d workspace(s) (%d unlinked, exclude updated=%v)\n",
			len(repo.Workspaces), unlinked, excludeChanged)
	}
	return 0
}

func unlinkAndPruneDirs(linkPath, wsRoot string) error {
	if err := os.Remove(linkPath); err != nil {
		return fmt.Errorf("remove symlink %s: %w", linkPath, err)
	}
	dir := filepath.Dir(linkPath)
	for isStrictlyInside(dir, wsRoot) {
		linfo, err := os.Lstat(dir)
		if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
			break
		}
		if err := syscall.Rmdir(dir); err != nil {
			break
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

func atomicSymlink(target, dest string) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create parent directory %s: %w", dir, err)
	}

	if linfo, err := os.Lstat(dest); err == nil && linfo.Mode()&os.ModeSymlink != 0 {
		if cur, rerr := os.Readlink(dest); rerr == nil && cur == target {
			return nil
		}
	}

	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Errorf("generate temp symlink name: %w", err)
	}
	tmpLink := filepath.Join(dir, ".dotlink-tmp-"+hex.EncodeToString(buf[:]))
	if err := os.Symlink(target, tmpLink); err != nil {
		return fmt.Errorf("create temp symlink %s: %w", tmpLink, err)
	}
	if err := os.Rename(tmpLink, dest); err != nil {
		_ = os.Remove(tmpLink)
		return fmt.Errorf("rename temp symlink to %s: %w", dest, err)
	}
	return nil
}
