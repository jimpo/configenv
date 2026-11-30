package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type devIno struct {
	dev uint64
	ino uint64
}

// inspectDotfiles checks <mainRoot>/.dotfiles without resolving past the
// .dotfiles entry itself. If it does not exist, exists is false and err is nil.
// Dangling symlinks or non-directory targets return an error.
func inspectDotfiles(mainRoot string) (exists bool, resolvedDotfiles string, err error) {
	dotfilesAnchor := filepath.Join(mainRoot, ".dotfiles")
	linfo, lerr := os.Lstat(dotfilesAnchor)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return false, "", nil
		}
		return false, "", fmt.Errorf("inspect %s: %w", dotfilesAnchor, lerr)
	}

	info, err := os.Stat(dotfilesAnchor)
	if err != nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return false, "", fmt.Errorf("dangling .dotfiles symlink at %s: %w", dotfilesAnchor, err)
		}
		return false, "", fmt.Errorf("stat %s: %w", dotfilesAnchor, err)
	}
	if !info.IsDir() {
		return false, "", fmt.Errorf("%s exists but is not a directory", dotfilesAnchor)
	}

	resolved, _ := evalSymlinksClean(dotfilesAnchor)
	return true, resolved, nil
}

// discoverOverlay walks <mainRoot>/.dotfiles following symlinks (with cycle
// detection) and returns a mapping from slash-normalized destination relative
// path to the anchored symlink target <mainRoot>/.dotfiles/<rawRelPath>.
func discoverOverlay(mainRoot string, stderr io.Writer) (map[string]string, error) {
	dotfilesAnchor := filepath.Join(mainRoot, ".dotfiles")
	rootInfo, err := os.Stat(dotfilesAnchor)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", dotfilesAnchor, err)
	}

	desired := make(map[string]string)
	sources := make(map[string]string)
	dirPrefixes := make(map[string]string)
	visited := make(map[devIno]bool)
	if st, ok := rootInfo.Sys().(*syscall.Stat_t); ok {
		visited[devIno{dev: uint64(st.Dev), ino: uint64(st.Ino)}] = true
	}

	var walk func(dirPath string, rawParts, destParts []string, depth int) error
	walk = func(dirPath string, rawParts, destParts []string, depth int) error {
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			return fmt.Errorf("read directory %s: %w", dirPath, err)
		}

		for _, entry := range entries {
			name := entry.Name()
			translated := translatePart(name)
			if shouldIgnoreOverlayEntry(name, translated, depth) {
				if depth == 0 && translated == ".dotfiles" {
					fmt.Fprintf(stderr, "dotlink: warning: skipping reserved root entry %q\n", name)
				}
				continue
			}

			fullPath := filepath.Join(dirPath, name)
			info, err := os.Stat(fullPath)
			if err != nil {
				if _, lerr := os.Lstat(fullPath); lerr == nil {
					if errors.Is(err, syscall.ELOOP) {
						fmt.Fprintf(stderr, "dotlink: warning: skipping symlink cycle at %s\n", fullPath)
					} else {
						fmt.Fprintf(stderr, "dotlink: warning: skipping broken symlink at %s: %v\n", fullPath, err)
					}
					continue
				}
				return fmt.Errorf("stat %s: %w", fullPath, err)
			}

			nextRaw := append(append([]string(nil), rawParts...), name)
			nextDest := append(append([]string(nil), destParts...), translated)

			if info.IsDir() {
				if st, ok := info.Sys().(*syscall.Stat_t); ok {
					id := devIno{dev: uint64(st.Dev), ino: uint64(st.Ino)}
					if visited[id] {
						fmt.Fprintf(stderr, "dotlink: warning: skipping symlink cycle at %s\n", fullPath)
						continue
					}
					visited[id] = true
					err = walk(fullPath, nextRaw, nextDest, depth+1)
					delete(visited, id)
					if err != nil {
						return err
					}
				} else {
					if err := walk(fullPath, nextRaw, nextDest, depth+1); err != nil {
						return err
					}
				}
				continue
			}

			destRel := strings.Join(nextDest, "/")
			rawRelDisplay := strings.Join(nextRaw, "/")
			if prevRaw, exists := sources[destRel]; exists {
				return fmt.Errorf("source path collision for %q: %q and %q", destRel, prevRaw, rawRelDisplay)
			}
			if childRaw, exists := dirPrefixes[destRel]; exists {
				return fmt.Errorf("source path collision for %q: file %q collides with directory of %q", destRel, rawRelDisplay, childRaw)
			}
			for i := 1; i < len(nextDest); i++ {
				anc := strings.Join(nextDest[:i], "/")
				if fileRaw, exists := sources[anc]; exists {
					return fmt.Errorf("source path collision for %q: file %q collides with directory of %q", anc, fileRaw, rawRelDisplay)
				}
				if _, exists := dirPrefixes[anc]; !exists {
					dirPrefixes[anc] = rawRelDisplay
				}
			}
			sources[destRel] = rawRelDisplay
			desired[destRel] = filepath.Join(dotfilesAnchor, filepath.Join(nextRaw...))
		}
		return nil
	}

	if err := walk(dotfilesAnchor, nil, nil, 0); err != nil {
		return nil, err
	}
	return desired, nil
}

func shouldIgnoreOverlayEntry(name, translated string, depth int) bool {
	switch name {
	case ".git", ".jj", ".DS_Store":
		return true
	}
	switch translated {
	case ".git", ".jj":
		return true
	}
	if depth == 0 {
		switch name {
		case ".gitignore", ".gitattributes", ".gitmodules":
			return true
		}
		if translated == ".dotfiles" {
			return true
		}
	}
	return false
}

func translatePart(part string) string {
	if strings.HasPrefix(part, "dot-") && len(part) > 4 {
		translated := "." + part[4:]
		if translated != "." && translated != ".." {
			return translated
		}
	}
	return part
}

func isStrictlyInside(target, base string) bool {
	if base == "" || !filepath.IsAbs(target) {
		return false
	}
	rel, err := filepath.Rel(base, filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isOwned(dest, mainRoot, resolvedDotfiles string) bool {
	target, err := os.Readlink(dest)
	if err != nil || !filepath.IsAbs(target) {
		return false
	}
	dotfilesAnchor := filepath.Join(mainRoot, ".dotfiles")
	return isStrictlyInside(target, dotfilesAnchor) || isStrictlyInside(target, resolvedDotfiles)
}
