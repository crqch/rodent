package toolkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func mustBuild(t *testing.T, specs []Spec, opts Options) []*Tool {
	t.Helper()
	tools, err := Build(specs, opts)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	return tools
}

func jsonArgs(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%#v): %v", v, err)
	}
	return b
}

func TestBuildValidation(t *testing.T) {
	t.Run("derived names and description defaults", func(t *testing.T) {
		tools := mustBuild(t, []Spec{
			{Service: "web.search", Adapter: "synthetic"},
			{Service: "repo.read.northstar.rodent", Adapter: "synthetic", Description: "custom description"},
			{Name: "explicit_name", Service: "svc", Adapter: "synthetic"},
		}, Options{})
		if len(tools) != 3 {
			t.Fatalf("got %d tools, want 3", len(tools))
		}
		wantNames := []string{"web_search", "repo_read_northstar_rodent", "explicit_name"}
		wantDesc := []string{"web.search", "custom description", "svc"}
		for i, tool := range tools {
			if tool.Name != wantNames[i] {
				t.Errorf("tool %d Name = %q, want %q", i, tool.Name, wantNames[i])
			}
			if tool.Description != wantDesc[i] {
				t.Errorf("tool %d Description = %q, want %q", i, tool.Description, wantDesc[i])
			}
		}
	})

	t.Run("default schemas per adapter", func(t *testing.T) {
		ws := t.TempDir()
		tools := mustBuild(t, []Spec{
			{Name: "syn", Service: "s", Adapter: "synthetic"},
			{Name: "fr", Service: "s", Adapter: "fs.read"},
			{Name: "fw", Service: "s", Adapter: "fs.write"},
			{Name: "fl", Service: "s", Adapter: "fs.list"},
			{Name: "cr", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{"sh"}},
			{Name: "hf", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{"example.com"}},
		}, Options{Workspace: ws})

		type schema struct {
			Type                 string                     `json:"type"`
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		parsed := make([]schema, len(tools))
		for i, tool := range tools {
			if err := json.Unmarshal(tool.Parameters, &parsed[i]); err != nil {
				t.Fatalf("%s parameters are not valid JSON: %v", tool.Name, err)
			}
			if parsed[i].Type != "object" {
				t.Errorf("%s schema type = %q, want object", tool.Name, parsed[i].Type)
			}
			if parsed[i].AdditionalProperties == nil || *parsed[i].AdditionalProperties {
				t.Errorf("%s schema additionalProperties should be false", tool.Name)
			}
		}

		wantRequired := map[string][]string{
			"syn": {"input"},
			"fr":  {"path"},
			"fw":  {"path", "content"},
			"fl":  nil,
			"cr":  {"program"},
			"hf":  {"url"},
		}
		wantProps := map[string][]string{
			"syn": {"input"},
			"fr":  {"path"},
			"fw":  {"path", "content"},
			"fl":  {"path"},
			"cr":  {"program", "args"},
			"hf":  {"url", "method", "body"},
		}
		for i, tool := range tools {
			if got, want := parsed[i].Required, wantRequired[tool.Name]; !equalStrings(got, want) {
				t.Errorf("%s required = %v, want %v", tool.Name, got, want)
			}
			for _, prop := range wantProps[tool.Name] {
				if _, ok := parsed[i].Properties[prop]; !ok {
					t.Errorf("%s schema missing property %q", tool.Name, prop)
				}
			}
			if len(parsed[i].Properties) != len(wantProps[tool.Name]) {
				t.Errorf("%s has %d properties, want %d", tool.Name, len(parsed[i].Properties), len(wantProps[tool.Name]))
			}
		}
	})

	t.Run("parameters override preserved", func(t *testing.T) {
		override := json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}},"required":["x"],"additionalProperties":false}`)
		tools := mustBuild(t, []Spec{
			{Name: "custom", Service: "s", Adapter: "synthetic", Parameters: override},
		}, Options{})
		if string(tools[0].Parameters) != string(override) {
			t.Errorf("Parameters = %s, want %s", tools[0].Parameters, override)
		}
	})

	t.Run("invalid parameters override", func(t *testing.T) {
		for _, raw := range []string{`[]`, `null`, `"string"`, `123`, `{bad`, `{"a":}`, `{} trailing`} {
			_, err := Build([]Spec{{Name: "t", Service: "s", Adapter: "synthetic", Parameters: json.RawMessage(raw)}}, Options{})
			if err == nil {
				t.Errorf("Build with parameters %q succeeded, want error", raw)
			}
		}
	})

	t.Run("workspace required and validated", func(t *testing.T) {
		specs := []Spec{
			{Name: "fr", Service: "s", Adapter: "fs.read"},
			{Name: "fw", Service: "s", Adapter: "fs.write"},
			{Name: "fl", Service: "s", Adapter: "fs.list"},
			{Name: "cr", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{"sh"}},
		}
		for _, spec := range specs {
			if _, err := Build([]Spec{spec}, Options{}); err == nil {
				t.Errorf("Build(%s) without workspace succeeded, want error", spec.Adapter)
			}
			if _, err := Build([]Spec{spec}, Options{Workspace: filepath.Join(t.TempDir(), "missing")}); err == nil {
				t.Errorf("Build(%s) with missing workspace succeeded, want error", spec.Adapter)
			}
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Build([]Spec{spec}, Options{Workspace: file}); err == nil {
				t.Errorf("Build(%s) with file workspace succeeded, want error", spec.Adapter)
			}
		}
	})

	t.Run("workspace symlink resolved to real path", func(t *testing.T) {
		base := t.TempDir()
		realDir := filepath.Join(base, "real")
		if err := os.Mkdir(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(realDir, link); err != nil {
			t.Fatal(err)
		}
		tool := mustBuild(t, []Spec{
			{Name: "fr", Service: "s", Adapter: "fs.read"},
		}, Options{Workspace: link})[0]
		want, err := filepath.EvalSymlinks(realDir)
		if err != nil {
			t.Fatal(err)
		}
		if tool.workspace != want {
			t.Errorf("resolved workspace = %q, want %q", tool.workspace, want)
		}
	})

	t.Run("build errors", func(t *testing.T) {
		ws := t.TempDir()
		cases := []struct {
			name  string
			specs []Spec
		}{
			{"missing service", []Spec{{Name: "x", Adapter: "synthetic"}}},
			{"whitespace service", []Spec{{Name: "x", Service: "  ", Adapter: "synthetic"}}},
			{"unknown adapter", []Spec{{Name: "x", Service: "s", Adapter: "bogus"}}},
			{"empty adapter", []Spec{{Name: "x", Service: "s"}}},
			{"invalid name spaces", []Spec{{Name: "bad name", Service: "s", Adapter: "synthetic"}}},
			{"invalid name dot", []Spec{{Name: "bad.name", Service: "s", Adapter: "synthetic"}}},
			{"invalid name too long", []Spec{{Name: strings.Repeat("a", 65), Service: "s", Adapter: "synthetic"}}},
			{"duplicate explicit names", []Spec{
				{Name: "dup", Service: "a", Adapter: "synthetic"},
				{Name: "dup", Service: "b", Adapter: "synthetic"},
			}},
			{"duplicate derived names", []Spec{
				{Service: "a.b", Adapter: "synthetic"},
				{Service: "a_b", Adapter: "synthetic"},
			}},
			{"cmd.run no allowed programs", []Spec{{Name: "c", Service: "s", Adapter: "cmd.run"}}},
			{"cmd.run slash program", []Spec{{Name: "c", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{"/bin/sh"}}}},
			{"cmd.run backslash program", []Spec{{Name: "c", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{`bin\sh`}}}},
			{"cmd.run NUL program", []Spec{{Name: "c", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{"a\x00b"}}}},
			{"cmd.run empty program", []Spec{{Name: "c", Service: "s", Adapter: "cmd.run", AllowedPrograms: []string{""}}}},
			{"http bad host URL", []Spec{{Name: "h", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{"http://example.com"}}}},
			{"http bad host path", []Spec{{Name: "h", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{"example.com/path"}}}},
			{"http bad wildcard", []Spec{{Name: "h", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{"*"}}}},
			{"http bad port", []Spec{{Name: "h", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{"example.com:bad"}}}},
			{"http empty host entry", []Spec{{Name: "h", Service: "s", Adapter: "http.fetch", AllowedHosts: []string{""}}}},
			{"negative timeout", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", TimeoutSeconds: -1}}},
			{"absurd timeout", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", TimeoutSeconds: maxTimeoutSeconds + 1}}},
			{"negative max output", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", MaxOutputBytes: -1}}},
			{"absurd max output", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", MaxOutputBytes: maxOutputBytesLimit + 1}}},
			{"negative max file", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", MaxFileBytes: -1}}},
			{"absurd max file", []Spec{{Name: "x", Service: "s", Adapter: "synthetic", MaxFileBytes: maxFileBytesLimit + 1}}},
		}
		_ = ws
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				opts := Options{Workspace: ws}
				if _, err := Build(tc.specs, opts); err == nil {
					t.Errorf("Build(%s) succeeded, want error", tc.name)
				}
			})
		}
	})

	t.Run("synthetic and http require no workspace", func(t *testing.T) {
		tools := mustBuild(t, []Spec{
			{Name: "s", Service: "svc", Adapter: "synthetic"},
			{Name: "h", Service: "svc", Adapter: "http.fetch"},
		}, Options{})
		if len(tools) != 2 {
			t.Fatalf("got %d tools, want 2", len(tools))
		}
	})

	t.Run("empty specs", func(t *testing.T) {
		tools, err := Build(nil, Options{})
		if err != nil || len(tools) != 0 {
			t.Fatalf("Build(nil) = %v, %v; want empty, nil", tools, err)
		}
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSynthetic(t *testing.T) {
	tool := mustBuild(t, []Spec{
		{Name: "syn", Service: "lab.query", Adapter: "synthetic"},
		{Name: "tpl", Service: "lab.template", Adapter: "synthetic", Reply: "name={name} service={service} input={input}"},
	}, Options{})

	res, err := tool[0].Execute(context.Background(), Call{Payload: "hello world"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := "synthetic reply from lab.query: hello world"; res.Output != want {
		t.Errorf("Output = %q, want %q", res.Output, want)
	}
	if res.Bytes != len(res.Output) {
		t.Errorf("Bytes = %d, want %d", res.Bytes, len(res.Output))
	}
	if want := fmt.Sprintf("synthetic reply (%d bytes)", len(res.Output)); res.Summary != want {
		t.Errorf("Summary = %q, want %q", res.Summary, want)
	}

	res, err = tool[0].Execute(context.Background(), Call{})
	if err != nil {
		t.Fatalf("Execute empty payload: %v", err)
	}
	if !strings.HasPrefix(res.Output, "synthetic reply from lab.query:") {
		t.Errorf("empty payload output = %q, want readable default reply", res.Output)
	}

	res, err = tool[1].Execute(context.Background(), Call{Payload: "abc"})
	if err != nil {
		t.Fatalf("Execute template: %v", err)
	}
	if want := "name=tpl service=lab.template input=abc"; res.Output != want {
		t.Errorf("template Output = %q, want %q", res.Output, want)
	}

	res, err = tool[1].Execute(context.Background(), Call{Payload: "{service}"})
	if err != nil {
		t.Fatalf("Execute template with placeholder payload: %v", err)
	}
	if want := "name=tpl service=lab.template input={service}"; res.Output != want {
		t.Errorf("template Output = %q, want %q", res.Output, want)
	}
}

func TestFSOperations(t *testing.T) {
	ws := t.TempDir()
	readTool := mustBuild(t, []Spec{{Name: "read", Service: "fs", Adapter: "fs.read"}}, Options{Workspace: ws})[0]
	writeTool := mustBuild(t, []Spec{{Name: "write", Service: "fs", Adapter: "fs.write"}}, Options{Workspace: ws})[0]
	listTool := mustBuild(t, []Spec{{Name: "list", Service: "fs", Adapter: "fs.list"}}, Options{Workspace: ws})[0]
	ctx := context.Background()

	// Empty root listing.
	res, err := listTool.Execute(ctx, Call{Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("list empty root: %v", err)
	}
	if res.Output != "" || res.Bytes != 0 {
		t.Errorf("empty list = %q (bytes %d), want empty", res.Output, res.Bytes)
	}
	if res.Summary != "listed 0 entries in ." {
		t.Errorf("empty list summary = %q", res.Summary)
	}

	// Write creates parent directories and uses 0644.
	res, err = writeTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"path": "dir/sub/file.txt", "content": "hello world",
	})})
	if err != nil {
		t.Fatalf("write nested: %v", err)
	}
	if want := "wrote 11 bytes to dir/sub/file.txt"; res.Output != want || res.Summary != want || res.Bytes != len(want) {
		t.Errorf("write result = %+v, want output/summary %q", res, want)
	}
	info, err := os.Stat(filepath.Join(ws, "dir/sub/file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("written file mode = %o, want 0644", info.Mode().Perm())
	}

	// Read it back.
	res, err = readTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"dir/sub/file.txt"}`)})
	if err != nil {
		t.Fatalf("read nested: %v", err)
	}
	if res.Output != "hello world" || res.Bytes != 11 || res.Summary != "read 11 bytes from dir/sub/file.txt" {
		t.Errorf("read result = %+v", res)
	}

	// Overwrite atomically with shorter content.
	_, err = writeTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"path": "dir/sub/file.txt", "content": "hi",
	})})
	if err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	res, err = readTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"dir/sub/file.txt"}`)})
	if err != nil || res.Output != "hi" {
		t.Fatalf("read after overwrite = %+v, %v; want hi", res, err)
	}

	// Empty content is allowed when the content field is present.
	if _, err := writeTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"empty.txt","content":""}`)}); err != nil {
		t.Fatalf("write empty content: %v", err)
	}
	res, err = readTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"empty.txt"}`)})
	if err != nil || res.Output != "" || res.Bytes != 0 {
		t.Fatalf("read empty file = %+v, %v", res, err)
	}

	// Listing is sorted and marks directories.
	for _, name := range []string{"a.txt", "z.txt"} {
		if _, err := writeTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": name, "content": name})}); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	res, err = listTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"."}`)})
	if err != nil {
		t.Fatalf("list root: %v", err)
	}
	if want := "a.txt\ndir/\nempty.txt\nz.txt"; res.Output != want {
		t.Errorf("list root = %q, want %q", res.Output, want)
	}
	if res.Summary != "listed 4 entries in ." {
		t.Errorf("list root summary = %q", res.Summary)
	}
	res, err = listTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"dir"}`)})
	if err != nil {
		t.Fatalf("list dir: %v", err)
	}
	if res.Output != "sub/" || res.Summary != "listed 1 entries in dir" {
		t.Errorf("list dir = %+v", res)
	}

	// Path validation and arg errors.
	badReadArgs := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`[]`),
		json.RawMessage(`{"path": 5}`),
		json.RawMessage(`{"path": "a.txt", "extra": 1}`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"path": "../outside"}`),
		json.RawMessage(`{"path": "/etc/passwd"}`),
		json.RawMessage(`{"path": "a\u0000b"}`),
		json.RawMessage(`{"path": "dir"}`),
		json.RawMessage(`{"path": "missing.txt"}`),
	}
	for _, args := range badReadArgs {
		if _, err := readTool.Execute(ctx, Call{Args: args}); err == nil {
			t.Errorf("read %s succeeded, want error", args)
		}
	}
	badWriteArgs := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`{"path": "x"}`),
		json.RawMessage(`{"path": "x", "content": 5}`),
		json.RawMessage(`{"path": "x", "content": "y", "extra": true}`),
		json.RawMessage(`{"path": "../escape.txt", "content": "x"}`),
		json.RawMessage(`{"path": "/tmp/escape.txt", "content": "x"}`),
		json.RawMessage(`{"path": "a\u0000b", "content": "x"}`),
		json.RawMessage(`{"path": "dir", "content": "x"}`),
		json.RawMessage(`{"path": ".", "content": "x"}`),
	}
	for _, args := range badWriteArgs {
		if _, err := writeTool.Execute(ctx, Call{Args: args}); err == nil {
			t.Errorf("write %s succeeded, want error", args)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ws), "escape.txt")); err == nil {
		t.Errorf("escape.txt was created outside workspace")
	}
	badListArgs := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`{"path": 5}`),
		json.RawMessage(`{"path": null}`),
		json.RawMessage(`{"path": "../"}`),
		json.RawMessage(`{"path": ""}`),
		json.RawMessage(`{"path": "a.txt"}`),
		json.RawMessage(`{"path": "x", "extra": 1}`),
	}
	for _, args := range badListArgs {
		if _, err := listTool.Execute(ctx, Call{Args: args}); err == nil {
			t.Errorf("list %s succeeded, want error", args)
		}
	}
}

func TestFSSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("outside secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "inside.txt"), []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(ws, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "outdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "new.txt"), filepath.Join(ws, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, "inside.txt"), filepath.Join(ws, "inlink.txt")); err != nil {
		t.Fatal(err)
	}

	readTool := mustBuild(t, []Spec{{Name: "read", Service: "fs", Adapter: "fs.read"}}, Options{Workspace: ws})[0]
	writeTool := mustBuild(t, []Spec{{Name: "write", Service: "fs", Adapter: "fs.write"}}, Options{Workspace: ws})[0]
	listTool := mustBuild(t, []Spec{{Name: "list", Service: "fs", Adapter: "fs.list"}}, Options{Workspace: ws})[0]
	ctx := context.Background()

	for _, p := range []string{"link.txt", "outdir/secret.txt"} {
		if res, err := readTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": p})}); err == nil {
			t.Errorf("read %q escaped symlink: got %q, want error", p, res.Output)
		}
	}
	if _, err := listTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": "outdir"})}); err == nil {
		t.Errorf("list through escaping symlink succeeded, want error")
	}

	for _, tc := range []struct{ path, content string }{
		{"link.txt", "overwrite"},
		{"outdir/new.txt", "escaped"},
		{"dangling", "escaped"},
	} {
		if _, err := writeTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": tc.path, "content": tc.content})}); err == nil {
			t.Errorf("write %q through symlink succeeded, want error", tc.path)
		}
	}
	got, err := os.ReadFile(secret)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "outside secret" {
		t.Errorf("outside secret was modified: %q", got)
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Errorf("write created file outside workspace")
	}

	// A symlink that stays inside the root remains usable.
	res, err := readTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": "inlink.txt"})})
	if err != nil || res.Output != "inside" {
		t.Errorf("read internal symlink = %+v, %v; want inside", res, err)
	}
}

func TestFSLimitsAndBinary(t *testing.T) {
	ws := t.TempDir()
	readTool := mustBuild(t, []Spec{{Name: "read", Service: "fs", Adapter: "fs.read", MaxFileBytes: 8}}, Options{Workspace: ws})[0]
	writeTool := mustBuild(t, []Spec{{Name: "write", Service: "fs", Adapter: "fs.write", MaxFileBytes: 8}}, Options{Workspace: ws})[0]
	ctx := context.Background()

	if _, err := writeTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"big.txt","content":"123456789"}`)}); err == nil {
		t.Errorf("write over max_file_bytes succeeded, want error")
	}
	if _, err := writeTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"max.txt","content":"12345678"}`)}); err != nil {
		t.Fatalf("write at max_file_bytes: %v", err)
	}
	res, err := readTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"max.txt"}`)})
	if err != nil || res.Output != "12345678" {
		t.Fatalf("read at max_file_bytes = %+v, %v", res, err)
	}

	if err := os.WriteFile(filepath.Join(ws, "external-big.txt"), []byte("123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readTool.Execute(ctx, Call{Args: json.RawMessage(`{"path":"external-big.txt"}`)}); err == nil {
		t.Errorf("read over max_file_bytes succeeded, want error")
	}

	binaryFiles := map[string][]byte{
		"nul.bin":    {0x00, 0x01, 0x02, 0x03},
		"utf8.bin":   {0xff, 0xfe, 0xfd},
		"ctrl.bin":   []byte(strings.Repeat("\x01", 20)),
		"control2":   {0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08},
		"invalidutf": []byte("valid prefix \xc3\x28"),
	}
	for name, data := range binaryFiles {
		if err := os.WriteFile(filepath.Join(ws, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Make sure ctrl is not accidentally truncated by the 8-byte limit before binary detection.
	bigReadTool := mustBuild(t, []Spec{{Name: "read", Service: "fs", Adapter: "fs.read"}}, Options{Workspace: ws})[0]
	for name := range binaryFiles {
		_, err := bigReadTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"path": name})})
		if err == nil {
			t.Errorf("read binary file %q succeeded, want error", name)
			continue
		}
		if !strings.Contains(err.Error(), "binary") {
			t.Errorf("read binary file %q error = %q, want mention of binary", name, err)
		}
	}
}

func TestCmdRun(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found in PATH")
	}
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Skip("env not found in PATH")
	}
	_ = shPath
	_ = envPath

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "marker.txt"), []byte("workspace-marker"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := mustBuild(t, []Spec{{
		Name:            "run",
		Service:         "cmd.local",
		Adapter:         "cmd.run",
		AllowedPrograms: []string{"sh", "env"},
		TimeoutSeconds:  5,
	}}, Options{Workspace: ws})[0]
	ctx := context.Background()

	// Runs in workspace cwd and sees workspace files.
	res, err := tool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "pwd -P; cat marker.txt"},
	})})
	if err != nil {
		t.Fatalf("run in workspace: %v", err)
	}
	if !strings.Contains(res.Output, tool.workspace) {
		t.Errorf("cwd output = %q, want %q", res.Output, tool.workspace)
	}
	if !strings.Contains(res.Output, "workspace-marker") {
		t.Errorf("output = %q, want marker contents", res.Output)
	}
	if res.Bytes != len(res.Output) {
		t.Errorf("Bytes = %d, want %d", res.Bytes, len(res.Output))
	}
	if want := fmt.Sprintf("sh exited 0 (%d bytes)", len(res.Output)); res.Summary != want {
		t.Errorf("Summary = %q, want %q", res.Summary, want)
	}

	// Environment is sanitized.
	t.Setenv("RODENT_TEST_SECRET", "super-secret-token")
	t.Setenv("RODENT_TEST_OTHER_SECRET", "another-secret-token")
	res, err = tool.Execute(ctx, Call{Args: json.RawMessage(`{"program":"env"}`)})
	if err != nil {
		t.Fatalf("run env: %v", err)
	}
	if strings.Contains(res.Output, "super-secret-token") || strings.Contains(res.Output, "RODENT_TEST_SECRET") ||
		strings.Contains(res.Output, "another-secret-token") || strings.Contains(res.Output, "RODENT_TEST_OTHER_SECRET") {
		t.Errorf("secret environment leaked into child:\n%s", res.Output)
	}
	envVars := make(map[string]string)
	for _, line := range strings.Split(strings.TrimRight(res.Output, "\n"), "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			t.Errorf("env output line without '=': %q", line)
			continue
		}
		envVars[key] = val
	}
	wantKeys := []string{"PATH", "LANG", "TZ", "HOME", "TMPDIR", "GOCACHE", "GOPATH"}
	if len(envVars) != len(wantKeys) {
		t.Errorf("child environment keys = %v, want exactly %v", envVars, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := envVars[key]; !ok {
			t.Errorf("child environment missing %s", key)
		}
	}
	if envVars["LANG"] != "C.UTF-8" {
		t.Errorf("LANG = %q, want C.UTF-8", envVars["LANG"])
	}
	if envVars["TZ"] != "UTC" {
		t.Errorf("TZ = %q, want UTC", envVars["TZ"])
	}
	if envVars["PATH"] == "" {
		t.Errorf("PATH is empty")
	}
	base := filepath.Dir(envVars["HOME"])
	if !strings.HasPrefix(filepath.Base(base), "rodent-tool-") {
		t.Errorf("temp base = %q, want rodent-tool-* prefix", base)
	}
	for _, key := range []string{"HOME", "TMPDIR", "GOCACHE", "GOPATH"} {
		if envVars[key] == "" || !strings.HasPrefix(envVars[key], base+string(filepath.Separator)) {
			t.Errorf("%s = %q, want inside %q", key, envVars[key], base)
		}
	}
	if envVars["HOME"] != filepath.Join(base, "home") ||
		envVars["TMPDIR"] != filepath.Join(base, "tmp") ||
		envVars["GOCACHE"] != filepath.Join(base, "gocache") ||
		envVars["GOPATH"] != filepath.Join(base, "gopath") {
		t.Errorf("unexpected temp env paths: %v", envVars)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Errorf("temporary environment %q was not removed (stat err = %v)", base, err)
	}

	// Validation errors.
	badArgs := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`{"program": 5}`),
		json.RawMessage(`{"program": "sh", "args": "not-array"}`),
		json.RawMessage(`{"program": "sh", "args": [1]}`),
		json.RawMessage(`{"program": "sh", "extra": true}`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"program": "cat"}`),
		json.RawMessage(`{"program": "/bin/sh"}`),
		json.RawMessage(`{"program": "sh", "args": ["-c", "echo a\u0000b"]}`),
	}
	for _, args := range badArgs {
		if _, err := tool.Execute(ctx, Call{Args: args}); err == nil {
			t.Errorf("run args %s succeeded, want error", args)
		}
	}

	// Nonzero exit includes captured combined output.
	_, err = tool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "echo stdout-boom; echo stderr-boom >&2; exit 7"},
	})})
	if err == nil {
		t.Fatalf("nonzero exit returned nil error")
	}
	for _, substr := range []string{"stdout-boom", "stderr-boom", "exit status 7"} {
		if !strings.Contains(err.Error(), substr) {
			t.Errorf("nonzero error = %q, want substring %q", err, substr)
		}
	}

	// Timeout returns quickly and includes output.
	timeoutTool := mustBuild(t, []Spec{{
		Name:            "timeout",
		Service:         "cmd.local",
		Adapter:         "cmd.run",
		AllowedPrograms: []string{"sh"},
		TimeoutSeconds:  1,
	}}, Options{Workspace: ws})[0]
	start := time.Now()
	_, err = timeoutTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "echo before-timeout; sleep 10"},
	})})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("timeout returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error = %q, want mention of timed out", err)
	}
	if !strings.Contains(err.Error(), "before-timeout") {
		t.Errorf("timeout error = %q, want captured output", err)
	}
	if elapsed > 4*time.Second {
		t.Errorf("timeout took %s, want under 4s", elapsed)
	}

	// Background descendants must not keep the call open or survive the main
	// process exiting 0.
	start = time.Now()
	res, err = tool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "sleep 30 >/dev/null 2>&1 & echo $! > bg.pid"},
	})})
	elapsed = time.Since(start)
	if err != nil {
		t.Fatalf("run with background child: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("background child kept cmd.run waiting for %s", elapsed)
	}
	pidData, rerr := os.ReadFile(filepath.Join(ws, "bg.pid"))
	if rerr != nil {
		t.Fatalf("read bg.pid: %v", rerr)
	}
	bgPID, perr := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if perr != nil || bgPID <= 0 {
		t.Fatalf("bad background pid %q: %v", pidData, perr)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		killErr := syscall.Kill(bgPID, 0)
		if errors.Is(killErr, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(bgPID, syscall.SIGKILL)
			t.Fatalf("background descendant %d survived cmd.run (kill(0)=%v)", bgPID, killErr)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Output truncation.
	truncTool := mustBuild(t, []Spec{{
		Name:            "trunc",
		Service:         "cmd.local",
		Adapter:         "cmd.run",
		AllowedPrograms: []string{"sh"},
		MaxOutputBytes:  8,
	}}, Options{Workspace: ws})[0]
	res, err = truncTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "printf 0123456789ABCDEF"},
	})})
	if err != nil {
		t.Fatalf("truncated run: %v", err)
	}
	if want := "01234567\n…[output truncated]"; res.Output != want {
		t.Errorf("truncated output = %q, want %q", res.Output, want)
	}
	if res.Bytes != len(res.Output) {
		t.Errorf("truncated Bytes = %d, want %d", res.Bytes, len(res.Output))
	}
	if want := fmt.Sprintf("sh exited 0 (%d bytes)", len(res.Output)); res.Summary != want {
		t.Errorf("truncated Summary = %q, want %q", res.Summary, want)
	}

	res, err = truncTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"program": "sh",
		"args":    []string{"-c", "printf hi"},
	})})
	if err != nil {
		t.Fatalf("small run: %v", err)
	}
	if res.Output != "hi" || strings.Contains(res.Output, "truncated") {
		t.Errorf("small output = %q, want hi without marker", res.Output)
	}
	if res.Summary != "sh exited 0 (2 bytes)" {
		t.Errorf("small summary = %q", res.Summary)
	}
}

func TestHTTPFetch(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/hello":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "hello world")
		case "/headers":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "ua=%s accept=%s", r.Header.Get("User-Agent"), r.Header.Get("Accept"))
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "method=%s ct=%s ua=%s accept=%s body=%s",
				r.Method, r.Header.Get("Content-Type"), r.Header.Get("User-Agent"),
				r.Header.Get("Accept"), string(body))
		case "/status":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusTeapot)
			io.WriteString(w, "teapot body")
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, strings.Repeat("Z", 500))
		case "/redirect-ok":
			http.Redirect(w, r, "/hello", http.StatusFound)
		case "/redirect-bad":
			http.Redirect(w, r, "http://localhost:1/hello", http.StatusFound)
		case "/r1":
			http.Redirect(w, r, "/r2", http.StatusFound)
		case "/r2":
			http.Redirect(w, r, "/r3", http.StatusFound)
		case "/r3":
			http.Redirect(w, r, "/hello", http.StatusFound)
		case "/r4":
			http.Redirect(w, r, "/r1", http.StatusFound)
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			io.WriteString(w, "late")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetch := mustBuild(t, []Spec{{
		Name:         "fetch",
		Service:      "web.local",
		Adapter:      "http.fetch",
		AllowedHosts: []string{"127.0.0.1"},
		AllowPrivate: true,
	}}, Options{})[0]
	fetchBig := mustBuild(t, []Spec{{
		Name:           "fetchBig",
		Service:        "web.local",
		Adapter:        "http.fetch",
		AllowedHosts:   []string{"127.0.0.1"},
		AllowPrivate:   true,
		MaxOutputBytes: 32,
	}}, Options{})[0]
	fetchNoPrivate := mustBuild(t, []Spec{{
		Name:         "fetchNoPrivate",
		Service:      "web.local",
		Adapter:      "http.fetch",
		AllowedHosts: []string{"127.0.0.1"},
		AllowPrivate: false,
	}}, Options{})[0]
	fetchLocalhostOnly := mustBuild(t, []Spec{{
		Name:         "fetchLocalhostOnly",
		Service:      "web.local",
		Adapter:      "http.fetch",
		AllowedHosts: []string{"localhost"},
		AllowPrivate: true,
	}}, Options{})[0]
	fetchNoHosts := mustBuild(t, []Spec{{
		Name:         "fetchNoHosts",
		Service:      "web.local",
		Adapter:      "http.fetch",
		AllowPrivate: true,
	}}, Options{})[0]
	ctx := context.Background()

	// GET.
	res, err := fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/hello"})})
	if err != nil {
		t.Fatalf("GET /hello: %v", err)
	}
	wantOutput := "HTTP 200 OK\nContent-Type: text/plain\n\nhello world"
	if res.Output != wantOutput {
		t.Errorf("GET output = %q, want %q", res.Output, wantOutput)
	}
	if res.Bytes != len(res.Output) {
		t.Errorf("GET Bytes = %d, want %d", res.Bytes, len(res.Output))
	}
	wantSummary := fmt.Sprintf("fetched %s/hello -> HTTP 200 (%d bytes)", srv.URL, len(res.Output))
	if res.Summary != wantSummary {
		t.Errorf("GET Summary = %q, want %q", res.Summary, wantSummary)
	}

	// Default headers.
	res, err = fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/headers"})})
	if err != nil {
		t.Fatalf("GET /headers: %v", err)
	}
	if !strings.Contains(res.Output, "ua=rodent-harness-tool/0.1") || !strings.Contains(res.Output, "accept=*/*") {
		t.Errorf("headers output = %q", res.Output)
	}

	// POST with body sets text/plain.
	res, err = fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{
		"url": srv.URL + "/echo", "method": "POST", "body": "ping body",
	})})
	if err != nil {
		t.Fatalf("POST /echo: %v", err)
	}
	for _, substr := range []string{
		"method=POST", "ct=text/plain", "ua=rodent-harness-tool/0.1", "accept=*/*", "body=ping body",
	} {
		if !strings.Contains(res.Output, substr) {
			t.Errorf("POST output = %q, want substring %q", res.Output, substr)
		}
	}

	// Host not in allowlist is rejected before hitting the server.
	atomic.StoreInt32(&hits, 0)
	if _, err := fetchLocalhostOnly.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/hello"})}); err == nil {
		t.Errorf("request to non-allowlisted host succeeded, want error")
	}
	if _, err := fetchNoHosts.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/hello"})}); err == nil {
		t.Errorf("request with empty allowlist succeeded, want error")
	}
	// Private/loopback destination is rejected unless AllowPrivate is true.
	if _, err := fetchNoPrivate.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/hello"})}); err == nil {
		t.Errorf("request to loopback with AllowPrivate=false succeeded, want error")
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("rejected requests hit server %d times, want 0", got)
	}

	// Redirects.
	res, err = fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/redirect-ok"})})
	if err != nil {
		t.Fatalf("allowed redirect: %v", err)
	}
	if !strings.Contains(res.Output, "hello world") {
		t.Errorf("allowed redirect output = %q", res.Output)
	}
	if _, err := fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/redirect-bad"})}); err == nil {
		t.Errorf("redirect to non-allowlisted host succeeded, want error")
	}
	res, err = fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/r1"})})
	if err != nil {
		t.Fatalf("redirect chain of 3: %v", err)
	}
	if !strings.Contains(res.Output, "hello world") {
		t.Errorf("3-redirect output = %q", res.Output)
	}
	if _, err := fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/r4"})}); err == nil {
		t.Errorf("redirect chain of 4 succeeded, want error")
	}

	// Response truncation.
	res, err = fetchBig.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/big"})})
	if err != nil {
		t.Fatalf("GET /big: %v", err)
	}
	if !strings.HasSuffix(res.Output, "\n…[response truncated]") {
		t.Errorf("truncated output missing marker: %q", res.Output)
	}
	if got := strings.Count(res.Output, "Z"); got != 32 {
		t.Errorf("truncated output has %d body bytes, want 32", got)
	}
	if res.Bytes != len(res.Output) {
		t.Errorf("truncated Bytes = %d, want %d", res.Bytes, len(res.Output))
	}

	// Non-2xx status is a normal Result.
	res, err = fetch.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/status"})})
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	for _, substr := range []string{"HTTP 418", "Content-Type: text/plain", "teapot body"} {
		if !strings.Contains(res.Output, substr) {
			t.Errorf("status output = %q, want substring %q", res.Output, substr)
		}
	}
	if !strings.Contains(res.Summary, "HTTP 418") {
		t.Errorf("status summary = %q, want HTTP 418", res.Summary)
	}

	// Bad methods, URLs, and args.
	badArgs := []json.RawMessage{
		json.RawMessage(`not json`),
		json.RawMessage(`[]`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"url": 5}`),
		json.RawMessage(`{"url": "` + srv.URL + `/hello", "headers": {"X-Test": "1"}}`),
		json.RawMessage(`{"url": "` + srv.URL + `/hello", "method": "PUT"}`),
		json.RawMessage(`{"url": "ftp://example.com/x"}`),
		json.RawMessage(`{"url": "file:///etc/passwd"}`),
		json.RawMessage(`{"url": "http:///x"}`),
		json.RawMessage(`{"url": "http://user:pass@127.0.0.1:1/x"}`),
		json.RawMessage(`{"url": "://bad"}`),
		json.RawMessage(`{"url": "http://127.0.0.1:1/bad\npath"}`),
	}
	for _, args := range badArgs {
		if _, err := fetch.Execute(ctx, Call{Args: args}); err == nil {
			t.Errorf("fetch args %s succeeded, want error", args)
		}
	}

	// Timeout.
	timeoutTool := mustBuild(t, []Spec{{
		Name:           "slow",
		Service:        "web.local",
		Adapter:        "http.fetch",
		AllowedHosts:   []string{"127.0.0.1"},
		AllowPrivate:   true,
		TimeoutSeconds: 1,
	}}, Options{})[0]
	start := time.Now()
	_, err = timeoutTool.Execute(ctx, Call{Args: jsonArgs(t, map[string]any{"url": srv.URL + "/slow"})})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("timeout request returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error = %q, want mention of timed out", err)
	}
	if elapsed > 4*time.Second {
		t.Errorf("http timeout took %s, want under 4s", elapsed)
	}
}

func TestHTTPFetchPortRestriction(t *testing.T) {
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "server-one")
	}))
	defer srv1.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "server-two")
	}))
	defer srv2.Close()
	u1, err := url.Parse(srv1.URL)
	if err != nil {
		t.Fatal(err)
	}
	tool := mustBuild(t, []Spec{{
		Name:         "fetch",
		Service:      "web.local",
		Adapter:      "http.fetch",
		AllowedHosts: []string{u1.Host}, // 127.0.0.1:<port of srv1> only
		AllowPrivate: true,
	}}, Options{})[0]
	res, err := tool.Execute(context.Background(), Call{Args: jsonArgs(t, map[string]any{"url": srv1.URL})})
	if err != nil || !strings.Contains(res.Output, "server-one") {
		t.Fatalf("allowed server: res=%+v err=%v", res, err)
	}
	if _, err := tool.Execute(context.Background(), Call{Args: jsonArgs(t, map[string]any{"url": srv2.URL})}); err == nil {
		t.Fatalf("fetch to same host on a different port succeeded, want allowlist port rejection")
	} else if !strings.Contains(err.Error(), "not in allowed_hosts") {
		t.Fatalf("unexpected port restriction error: %v", err)
	}
}

func TestHostAllowlistMatching(t *testing.T) {
	tool := mustBuild(t, []Spec{{
		Name:    "f",
		Service: "s",
		Adapter: "http.fetch",
		AllowedHosts: []string{
			"Example.COM:8443",
			"*.Example.ORG:443",
			"[::1]:8080",
			"127.0.0.1",
		},
	}}, Options{})[0]

	cases := []struct {
		host string
		port string
		want bool
	}{
		{"example.com", "8443", true},
		{"EXAMPLE.COM", "8443", true},
		{"example.com", "443", false},
		{"example.com", "80", false},
		{"api.example.org", "443", true},
		{"deep.api.example.org", "443", true},
		{"api.example.org", "8443", false},
		{"example.org", "443", false},
		{"badexample.org", "443", false},
		{"::1", "8080", true},
		{"::1", "80", false},
		{"127.0.0.1", "80", true},
		{"127.0.0.1", "443", true},
		{"other.example", "443", false},
	}
	for _, tc := range cases {
		if got := tool.hostAllowed(tc.host, tc.port); got != tc.want {
			t.Errorf("hostAllowed(%q, %q) = %v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
	if got := effectivePort(mustURL(t, "https://api.example.org/v1")); got != "443" {
		t.Errorf("effectivePort(https default) = %q, want 443", got)
	}
	if got := effectivePort(mustURL(t, "http://api.example.org:8080/v1")); got != "8080" {
		t.Errorf("effectivePort(explicit) = %q, want 8080", got)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip     string
		public bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"93.184.216.34", true},
		{"2606:4700:4700::1111", true},
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false},
		{"100.64.0.1", false},
		{"0.0.0.0", false},
		{"224.0.0.1", false},
		{"255.255.255.255", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"::1", false},
		{"::", false},
		{"fc00::1", false},
		{"fd12::1", false},
		{"fe80::1", false},
		{"fec0::1", false},
		{"ff02::1", false},
		{"2001:db8::1", false},
		{"64:ff9b::7f00:1", false},                      // NAT64 -> 127.0.0.1
		{"64:ff9b:1::a00:1", false},                     // local-use NAT64 -> 10.0.0.1
		{"2002:7f00:1::", false},                        // 6to4 -> 127.0.0.1
		{"2002:0a00:0001::", false},                     // 6to4 -> 10.0.0.1
		{"2002:0808:0808::", true},                      // 6to4 -> 8.8.8.8
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", false}, // Teredo doc/private embedded
		{"2001:0:0808:0808:0000:0000:fefe:fefe", true},  // Teredo public server+client
		{"100::1", false},                               // discard-only prefix
	}
	for _, tc := range cases {
		ip := net.ParseIP(tc.ip)
		if ip == nil {
			t.Fatalf("bad test IP %q", tc.ip)
		}
		if got := isPublicIP(ip); got != tc.public {
			t.Errorf("isPublicIP(%s) = %v, want %v", tc.ip, got, tc.public)
		}
	}
}
