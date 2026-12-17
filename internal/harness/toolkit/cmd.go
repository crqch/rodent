package toolkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	remaining := c.limit - c.buf.Len()
	if remaining > 0 {
		if len(p) <= remaining {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:remaining])
			c.truncated = true
		}
	} else {
		c.truncated = true
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.buf.String()
	if c.truncated {
		s += "\n…[output truncated]"
	}
	return s
}

func (t *Tool) execCmdRun(ctx context.Context, call Call) (Result, error) {
	var args struct {
		Program string   `json:"program"`
		Args    []string `json:"args"`
	}
	if err := decodeArgs(call.Args, &args); err != nil {
		return Result{}, err
	}
	if args.Program == "" {
		return Result{}, errors.New("program is required")
	}
	if err := validateProgramName(args.Program); err != nil {
		return Result{}, fmt.Errorf("invalid program %q: %w", args.Program, err)
	}
	if _, ok := t.allowedProgs[args.Program]; !ok {
		return Result{}, fmt.Errorf("program %q is not allowed", args.Program)
	}
	for i, arg := range args.Args {
		if strings.IndexByte(arg, 0) >= 0 {
			return Result{}, fmt.Errorf("argument %d contains a NUL byte", i)
		}
	}

	tempBase, err := os.MkdirTemp("", "rodent-tool-")
	if err != nil {
		return Result{}, fmt.Errorf("create temporary environment: %w", err)
	}
	defer os.RemoveAll(tempBase)
	if abs, err := filepath.Abs(tempBase); err == nil {
		tempBase = abs
	}

	home := filepath.Join(tempBase, "home")
	tmpDir := filepath.Join(tempBase, "tmp")
	goCache := filepath.Join(tempBase, "gocache")
	goPath := filepath.Join(tempBase, "gopath")
	for _, dir := range []string{home, tmpDir, goCache, goPath} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return Result{}, fmt.Errorf("prepare temporary environment: %w", err)
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, args.Program, args.Args...)
	configureProcessGroup(cmd)
	cmd.WaitDelay = time.Second
	cmd.Dir = t.workspace
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"LANG=C.UTF-8",
		"TZ=UTC",
		"HOME=" + home,
		"TMPDIR=" + tmpDir,
		"GOCACHE=" + goCache,
		"GOPATH=" + goPath,
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("create output pipe: %w", err)
	}
	buf := &cappedBuffer{limit: t.maxOutput}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return Result{}, fmt.Errorf("start program %q: %w", args.Program, err)
	}
	// The parent closes its write end; the child (and any descendants) hold
	// the write end. Reading in a goroutine keeps Wait from blocking on
	// inherited descriptors after the main process exits.
	_ = pw.Close()
	readDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(buf, pr)
		_ = pr.Close()
		close(readDone)
	}()

	waitErr := cmd.Wait()
	// A command can exit 0 while leaving background descendants running. They
	// may hold the output pipe open or mutate the workspace later, so always
	// kill the whole process group after the main process exits.
	killProcessGroupAfterWait(cmd)
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		_ = pr.Close()
		<-readDone
	}
	output := buf.String()

	if waitErr != nil {
		prefix := fmt.Sprintf("program %q failed (%v)", args.Program, waitErr)
		switch {
		case errors.Is(runCtx.Err(), context.DeadlineExceeded):
			prefix = fmt.Sprintf("program %q timed out after %s", args.Program, t.timeout)
		case errors.Is(runCtx.Err(), context.Canceled):
			prefix = fmt.Sprintf("program %q canceled", args.Program)
		}
		if output == "" {
			return Result{}, errors.New(prefix)
		}
		return Result{}, fmt.Errorf("%s; output:\n%s", prefix, output)
	}

	summary := fmt.Sprintf("%s exited 0 (%d bytes)", args.Program, len(output))
	return Result{Output: output, Bytes: len(output), Summary: summary}, nil
}
