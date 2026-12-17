package toolkit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func (t *Tool) execFSRead(call Call) (Result, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(call.Args, &args); err != nil {
		return Result{}, err
	}
	if args.Path == "" {
		return Result{}, errors.New("path is required")
	}

	realPath, clean, err := t.resolveExistingPath(args.Path)
	if err != nil {
		return Result{}, err
	}

	info, err := os.Stat(realPath)
	if err != nil {
		return Result{}, fmt.Errorf("stat %q: %w", clean, err)
	}
	if !info.Mode().IsRegular() {
		return Result{}, fmt.Errorf("path %q is not a regular file", clean)
	}
	if info.Size() > int64(t.maxFile) {
		return Result{}, fmt.Errorf("file %q is too large: %d bytes (max_file_bytes is %d)", clean, info.Size(), t.maxFile)
	}

	f, err := os.Open(realPath)
	if err != nil {
		return Result{}, fmt.Errorf("open %q: %w", clean, err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, int64(t.maxFile)+1))
	if err != nil {
		return Result{}, fmt.Errorf("read %q: %w", clean, err)
	}
	if len(data) > t.maxFile {
		return Result{}, fmt.Errorf("file %q exceeds max_file_bytes (%d)", clean, t.maxFile)
	}
	if looksBinary(data) {
		return Result{}, fmt.Errorf("binary file not supported: %q contains NUL/control bytes or invalid UTF-8", clean)
	}

	output := string(data)
	return Result{
		Output:  output,
		Bytes:   len(output),
		Summary: fmt.Sprintf("read %d bytes from %s", len(data), clean),
	}, nil
}

func (t *Tool) execFSWrite(call Call) (Result, error) {
	var args struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if err := decodeArgs(call.Args, &args); err != nil {
		return Result{}, err
	}
	if args.Path == "" {
		return Result{}, errors.New("path is required")
	}
	if args.Content == nil {
		return Result{}, errors.New("content is required")
	}
	content := *args.Content
	if len(content) > t.maxFile {
		return Result{}, fmt.Errorf("content is too large: %d bytes (max_file_bytes is %d)", len(content), t.maxFile)
	}

	clean, err := cleanRelPath(args.Path)
	if err != nil {
		return Result{}, err
	}
	if clean == "." {
		return Result{}, fmt.Errorf("path %q does not name a file", args.Path)
	}

	target := filepath.Join(t.workspace, clean)
	finalPath, err := t.resolveWritePath(clean, target)
	if err != nil {
		return Result{}, err
	}
	parent := filepath.Dir(finalPath)
	if !withinRoot(t.workspace, parent) {
		return Result{}, fmt.Errorf("path %q escapes workspace", clean)
	}

	tmp, err := os.CreateTemp(parent, ".rodent-write-*")
	if err != nil {
		return Result{}, fmt.Errorf("create temp file for %q: %w", clean, err)
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.WriteString(tmp, content); err != nil {
		_ = tmp.Close()
		return Result{}, fmt.Errorf("write %q: %w", clean, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return Result{}, fmt.Errorf("chmod %q: %w", clean, err)
	}
	if err := tmp.Close(); err != nil {
		return Result{}, fmt.Errorf("close %q: %w", clean, err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return Result{}, fmt.Errorf("rename into %q: %w", clean, err)
	}
	renamed = true

	out := fmt.Sprintf("wrote %d bytes to %s", len(content), clean)
	return Result{Output: out, Bytes: len(out), Summary: out}, nil
}

func (t *Tool) execFSList(call Call) (Result, error) {
	var args struct {
		Path *string `json:"path"`
	}
	if err := decodeArgs(call.Args, &args); err != nil {
		return Result{}, err
	}
	rel := "."
	if args.Path != nil {
		if *args.Path == "" {
			return Result{}, errors.New("path must not be empty")
		}
		rel = *args.Path
	}

	realPath, clean, err := t.resolveExistingPath(rel)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return Result{}, fmt.Errorf("stat %q: %w", clean, err)
	}
	if !info.IsDir() {
		return Result{}, fmt.Errorf("path %q is not a directory", clean)
	}

	entries, err := os.ReadDir(realPath)
	if err != nil {
		return Result{}, fmt.Errorf("list %q: %w", clean, err)
	}
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		lines = append(lines, name)
	}
	output := strings.Join(lines, "\n")
	return Result{
		Output:  output,
		Bytes:   len(output),
		Summary: fmt.Sprintf("listed %d entries in %s", len(entries), clean),
	}, nil
}

func cleanRelPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return "", errors.New("path must not contain NUL bytes")
	}
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return "", fmt.Errorf("path %q must be relative to the workspace", p)
	}
	clean := filepath.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", p)
	}
	return clean, nil
}

func withinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func (t *Tool) resolveExistingPath(p string) (realPath, clean string, err error) {
	clean, err = cleanRelPath(p)
	if err != nil {
		return "", "", err
	}
	target := filepath.Join(t.workspace, clean)
	realPath, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", "", fmt.Errorf("resolve %q: %w", p, err)
	}
	if !withinRoot(t.workspace, realPath) {
		return "", "", fmt.Errorf("path %q escapes workspace", p)
	}
	return realPath, clean, nil
}

func (t *Tool) resolveWritePath(clean, target string) (string, error) {
	root := t.workspace

	if _, err := os.Lstat(target); err == nil {
		realPath, err := filepath.EvalSymlinks(target)
		if err != nil {
			return "", fmt.Errorf("resolve %q: %w", clean, err)
		}
		if !withinRoot(root, realPath) {
			return "", fmt.Errorf("path %q escapes workspace", clean)
		}
		info, err := os.Stat(realPath)
		if err != nil {
			return "", fmt.Errorf("stat %q: %w", clean, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("path %q is a directory", clean)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("path %q is not a regular file", clean)
		}
		return realPath, nil
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("stat %q: %w", clean, err)
	}

	parentRel := filepath.Dir(clean)
	parentPath := filepath.Join(root, parentRel)

	existing := parentPath
	var missing []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("stat parent of %q: %w", clean, err)
		}
		if existing == root {
			return "", fmt.Errorf("workspace root is unavailable")
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = filepath.Dir(existing)
	}

	resolvedAncestor, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", fmt.Errorf("resolve parent of %q: %w", clean, err)
	}
	if !withinRoot(root, resolvedAncestor) {
		return "", fmt.Errorf("path %q escapes workspace", clean)
	}
	ancestorInfo, err := os.Stat(resolvedAncestor)
	if err != nil {
		return "", fmt.Errorf("stat parent of %q: %w", clean, err)
	}
	if !ancestorInfo.IsDir() {
		return "", fmt.Errorf("parent of %q is not a directory", clean)
	}

	parentResolved := resolvedAncestor
	for _, comp := range missing {
		next := filepath.Join(parentResolved, comp)
		if err := os.Mkdir(next, 0o755); err != nil {
			if os.IsExist(err) {
				realNext, evalErr := filepath.EvalSymlinks(next)
				if evalErr == nil && withinRoot(root, realNext) {
					if info, statErr := os.Stat(realNext); statErr == nil && info.IsDir() {
						parentResolved = realNext
						continue
					}
				}
			}
			return "", fmt.Errorf("create directory for %q: %w", clean, err)
		}
		parentResolved = next
	}

	finalPath := filepath.Join(parentResolved, filepath.Base(clean))
	if !withinRoot(root, finalPath) {
		return "", fmt.Errorf("path %q escapes workspace", clean)
	}
	return finalPath, nil
}

func looksBinary(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return true
	}
	controls := 0
	for _, b := range data {
		if (b < 0x20 && b != '\n' && b != '\r' && b != '\t') || b == 0x7f {
			controls++
		}
	}
	return len(data) > 0 && controls*10 > len(data)
}
