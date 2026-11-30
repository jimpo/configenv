package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	excludeStartMarker = "# >>> dotlink (managed; do not edit) >>>"
	excludeEndMarker   = "# <<< dotlink <<<"
)

type excludeState struct {
	path          string
	existed       bool
	mode          os.FileMode
	raw           []byte
	hasBlock      bool
	prefix        string
	suffix        string
	managedPaths  []string
	managedSet    map[string]bool
}

func acquireLock(gitCommonDir string) (func(), error) {
	infoDir := filepath.Join(gitCommonDir, "info")
	if err := os.MkdirAll(infoDir, 0o755); err != nil {
		return nil, fmt.Errorf("create info directory %s: %w", infoDir, err)
	}
	lockPath := filepath.Join(infoDir, ".dotlink.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("acquire flock on %s: %w", lockPath, err)
		}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func excludeFilePath(gitCommonDir string) string {
	return filepath.Join(gitCommonDir, "info", "exclude")
}

func readExcludeState(gitCommonDir string) (*excludeState, error) {
	p := excludeFilePath(gitCommonDir)
	st := &excludeState{
		path:       p,
		mode:       0o644,
		managedSet: make(map[string]bool),
	}

	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return nil, fmt.Errorf("stat %s: %w", p, err)
	}
	st.existed = true
	st.mode = info.Mode().Perm()

	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	st.raw = raw
	content := string(raw)

	type lineSpan struct {
		start int
		end   int // exclusive, includes trailing '\n' if present
		text  string
	}
	var lines []lineSpan
	pos := 0
	for pos < len(content) {
		idx := strings.IndexByte(content[pos:], '\n')
		var end int
		if idx == -1 {
			end = len(content)
		} else {
			end = pos + idx + 1
		}
		trimmed := strings.TrimRight(content[pos:end], "\r\n")
		lines = append(lines, lineSpan{start: pos, end: end, text: trimmed})
		pos = end
	}

	var startIdx, endIdx int
	startCount, endCount := 0, 0
	for i, l := range lines {
		switch l.text {
		case excludeStartMarker:
			startIdx = i
			startCount++
		case excludeEndMarker:
			endIdx = i
			endCount++
		}
	}

	if startCount == 0 && endCount == 0 {
		st.prefix = content
		return st, nil
	}
	if startCount != 1 || endCount != 1 || endIdx <= startIdx {
		return nil, fmt.Errorf("corrupted dotlink exclude markers in %s", p)
	}

	st.hasBlock = true
	st.prefix = content[:lines[startIdx].start]
	st.suffix = content[lines[endIdx].end:]

	for i := startIdx + 1; i < endIdx; i++ {
		line := lines[i].text
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "/")
		rel := unescapeGitignore(line)
		if !st.managedSet[rel] {
			st.managedSet[rel] = true
			st.managedPaths = append(st.managedPaths, rel)
		}
	}

	return st, nil
}

func renderExcludeWithManaged(st *excludeState, paths []string) ([]byte, error) {
	sorted := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			sorted = append(sorted, p)
		}
	}
	sort.Strings(sorted)

	var block strings.Builder
	block.WriteString(excludeStartMarker)
	block.WriteByte('\n')
	for _, p := range sorted {
		escaped, err := escapeGitignore(p)
		if err != nil {
			return nil, err
		}
		block.WriteByte('/')
		block.WriteString(escaped)
		block.WriteByte('\n')
	}
	block.WriteString(excludeEndMarker)
	block.WriteByte('\n')

	var out strings.Builder
	out.WriteString(st.prefix)
	if !st.hasBlock && len(st.prefix) > 0 && !strings.HasSuffix(st.prefix, "\n") {
		out.WriteByte('\n')
	}
	out.WriteString(block.String())
	out.WriteString(st.suffix)
	return []byte(out.String()), nil
}

func renderExcludeWithoutManaged(st *excludeState) []byte {
	if !st.hasBlock {
		return st.raw
	}
	return []byte(st.prefix + st.suffix)
}

func writeExcludeAtomically(st *excludeState, newContent []byte) (changed bool, err error) {
	if st.existed && bytes.Equal(st.raw, newContent) {
		return false, nil
	}

	dir := filepath.Dir(st.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("create directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".exclude-*")
	if err != nil {
		return false, fmt.Errorf("create temp exclude file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	if err := tmp.Chmod(st.mode); err != nil {
		cleanup()
		return false, fmt.Errorf("chmod temp exclude file: %w", err)
	}
	if _, err := tmp.Write(newContent); err != nil {
		cleanup()
		return false, fmt.Errorf("write temp exclude file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return false, fmt.Errorf("sync temp exclude file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("close temp exclude file: %w", err)
	}
	if err := os.Rename(tmpName, st.path); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("rename temp exclude file to %s: %w", st.path, err)
	}
	return true, nil
}

func escapeGitignore(relPath string) (string, error) {
	if strings.ContainsAny(relPath, "\r\n") {
		return "", fmt.Errorf("unsupported newline in path %q", relPath)
	}
	var b strings.Builder
	b.Grow(len(relPath))
	for i := 0; i < len(relPath); i++ {
		c := relPath[i]
		switch c {
		case '\\', '*', '?', '[', ']':
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	s := b.String()
	if strings.HasSuffix(s, " ") {
		s = s[:len(s)-1] + `\ `
	}
	return s, nil
}

func unescapeGitignore(pattern string) string {
	var b strings.Builder
	b.Grow(len(pattern))
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			i++
		}
		b.WriteByte(pattern[i])
	}
	return b.String()
}
