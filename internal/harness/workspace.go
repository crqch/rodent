package harness

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// NewRunID returns a timestamped run identifier with a short random suffix.
func NewRunID(now time.Time) string { return generateRunID(now) }

// CopyDir copies a directory tree of regular files and directories. Symlinks
// are rejected so a copied workspace cannot smuggle in files outside the
// source tree.
func CopyDir(src, dst string) error {
	resolved, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("workspace source: %w", err)
	}
	src = resolved
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("workspace source: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace source %s is not a directory", src)
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("workspace contains a symlink (%s); refusing to copy", rel)
		case info.Mode().IsRegular():
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			mode := info.Mode().Perm()
			if mode&0o111 != 0 {
				mode = 0o755
			} else {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				in.Close()
				return err
			}
			_, copyErr := io.Copy(out, in)
			closeErr := out.Close()
			in.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		default:
			return fmt.Errorf("workspace contains an unsupported file type (%s)", rel)
		}
	})
}

// PrepareWorkspace returns the workspace path to use for a run. When ephemeral
// is true, it copies source into <transcriptDir>/workspaces/<runID>/workspace
// so mutating tool calls never modify the fixture in place.
func PrepareWorkspace(ephemeral bool, source, transcriptDir, runID string) (string, error) {
	if !ephemeral {
		return source, nil
	}
	if source == "" {
		return "", fmt.Errorf("ephemeral_workspace requires workspace to be set")
	}
	srcAbs, err := filepath.Abs(source)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	if transcriptDir == "" {
		transcriptDir = DefaultTranscriptDir
	}
	base := filepath.Join(transcriptDir, "workspaces", runID, "workspace")
	dstAbs, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("resolve workspace destination: %w", err)
	}
	if _, err := os.Stat(dstAbs); err == nil {
		return "", fmt.Errorf("ephemeral workspace %s already exists", dstAbs)
	}
	if err := CopyDir(srcAbs, dstAbs); err != nil {
		return "", err
	}
	return dstAbs, nil
}
