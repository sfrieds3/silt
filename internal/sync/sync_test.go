package sync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
)

// fakeSSH installs a SILT_SSH that ignores the destination and runs the command locally with
// HOME pointed at remoteHome, so probes and rsync exercise their real code paths.
func fakeSSH(t *testing.T, remoteHome string) {
	t.Helper()
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	script := filepath.Join(t.TempDir(), "fake-ssh")
	body := "#!/bin/sh\n# usage: fake-ssh DEST CMD...\nshift\nexport HOME=" + shellQuote(remoteHome) + "\ncd \"$HOME\"\nexec sh -c \"$*\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SILT_SSH", script)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSyncDefaultsSkipsMissingLocations(t *testing.T) {
	remote := t.TempDir()
	// The remote only has Pi and Claude Code; no side sessions, subagents, or Codex.
	write(t, filepath.Join(remote, ".pi/agent/sessions/--work-demo-app--/s1.jsonl"), `{"type":"session","id":"s1"}`+"\n")
	write(t, filepath.Join(remote, ".pi/agent/sessions/--work-demo-app--/notes.txt"), "not a transcript\n")
	write(t, filepath.Join(remote, ".claude/projects/-work-demo-app/c1.jsonl"), `{"type":"user"}`+"\n")
	fakeSSH(t, remote)

	cfgPath := filepath.Join(t.TempDir(), "c.toml")
	mirror := t.TempDir()
	os.WriteFile(cfgPath, []byte("host = \"laptop\"\nmirror = \""+mirror+"\"\n[[remote]]\nname = \"box\"\n"), 0o600)
	c, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	var logs []string
	res := Run(context.Background(), c, Options{Log: func(f string, a ...any) { logs = append(logs, f) }})
	got := map[string]string{}
	for _, r := range res {
		switch {
		case r.Err != nil:
			t.Fatalf("%s/%s: %v", r.Remote, r.Source, r.Err)
		case r.Skipped:
			got[r.Source] = "skipped"
		default:
			got[r.Source] = "synced"
		}
	}
	want := map[string]string{"pi": "synced", "claude": "synced", "pi-side": "skipped", "pi-sub": "skipped", "codex": "skipped"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q (all: %v)", k, got[k], v, got)
		}
	}
	if _, err := os.Stat(filepath.Join(mirror, "box/pi/--work-demo-app--/s1.jsonl")); err != nil {
		t.Errorf("pi transcript not mirrored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mirror, "box/pi/--work-demo-app--/notes.txt")); err == nil {
		t.Error("non-jsonl file should not be mirrored")
	}
	if _, err := os.Stat(filepath.Join(mirror, "box/claude/-work-demo-app/c1.jsonl")); err != nil {
		t.Errorf("claude transcript not mirrored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mirror, "box/codex")); err == nil {
		t.Error("skipped source should not create a mirror dir")
	}

	// Pruning on the remote never deletes mirrored history.
	os.Remove(filepath.Join(remote, ".pi/agent/sessions/--work-demo-app--/s1.jsonl"))
	Run(context.Background(), c, Options{})
	if _, err := os.Stat(filepath.Join(mirror, "box/pi/--work-demo-app--/s1.jsonl")); err != nil {
		t.Error("mirror lost a transcript the remote pruned")
	}
}

func TestExplicitMissingRootFails(t *testing.T) {
	remote := t.TempDir()
	fakeSSH(t, remote)
	cfgPath := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(cfgPath, []byte("host = \"laptop\"\nmirror = \""+t.TempDir()+"\"\n[[remote]]\nname = \"box\"\ndefaults = false\n[[remote.source]]\nname = \"pi\"\nroot = \"~/does-not-exist\"\n"), 0o600)
	c, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	res := Run(context.Background(), c, Options{})
	if len(res) != 1 || res[0].Err == nil {
		t.Fatalf("explicit root that does not exist must fail loudly: %+v", res)
	}
}

func TestProbeQuotesPaths(t *testing.T) {
	remote := t.TempDir()
	os.MkdirAll(filepath.Join(remote, "has space/it's"), 0o700)
	fakeSSH(t, remote)
	found, err := Probe(context.Background(), "box", []string{"~/has space/it's", "~/missing", "~/$(touch pwned)"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(found, "|") != "~/has space/it's" {
		t.Fatalf("found %v", found)
	}
	if _, err := os.Stat(filepath.Join(remote, "pwned")); err == nil {
		t.Fatal("probe executed a path as a command")
	}
}

func TestParseTransfers(t *testing.T) {
	out := strings.Join([]string{
		"sending incremental file list",
		">f+++++++++|10|new.jsonl",
		">f.s.......|25|changed.jsonl",
		"cd+++++++++|96|dir/",
		".f          |99|unchanged.jsonl",
		"sent 35 bytes  received 12 bytes  0.01 bytes/sec",
	}, "\n")
	files, bytes := parseTransfers(out)
	if files != 2 || bytes != 35 {
		t.Fatalf("got %d files, %d bytes; want 2 files, 35 bytes", files, bytes)
	}
}

func TestArgsUsesItemizeFormat(t *testing.T) {
	args := strings.Join(Args("box", config.Source{Root: "~/.pi/agent/sessions", Include: []string{"*.jsonl"}}, "/m/box/pi", false), " ")
	if !strings.Contains(args, "--out-format=%i|%l|%n") {
		t.Errorf("args should itemize transfers: %q", args)
	}
	if strings.Contains(args, "stats1") {
		t.Errorf("args should not print rsync stats: %q", args)
	}
}

func TestResultHint(t *testing.T) {
	cases := []struct {
		name string
		r    Result
		want string
	}{
		{"auth", Result{SSH: "box", Err: errors.New("exit status 255"), Stderr: "user@box: Permission denied (publickey)."}, "key auth"},
		{"unreachable", Result{SSH: "box", Err: errors.New("exit status 255"), Stderr: "ssh: Could not resolve hostname box"}, "unreachable"},
		{"generic", Result{SSH: "box", Err: errors.New("exit status 23")}, "check ssh access"},
	}
	for _, tc := range cases {
		if got := tc.r.Hint(); !strings.Contains(got, tc.want) {
			t.Errorf("%s: hint %q does not contain %q", tc.name, got, tc.want)
		}
	}
}

func TestResultState(t *testing.T) {
	cases := []struct {
		r    Result
		want string
	}{
		{Result{Skipped: true}, "skipped"},
		{Result{Err: errors.New("boom")}, "failed"},
		{Result{}, "up-to-date"},
		{Result{Files: 2}, "synced"},
		{Result{Files: 2, DryRun: true}, "would-sync"},
	}
	for _, tc := range cases {
		if got := tc.r.State(); got != tc.want {
			t.Errorf("%+v: got %q want %q", tc.r, got, tc.want)
		}
	}
}

func TestRemoveMirrorFilesStaysInsideMirror(t *testing.T) {
	mirror := t.TempDir()
	inside := filepath.Join(mirror, "box/pi/demo/s1.jsonl")
	outside := filepath.Join(t.TempDir(), "local.jsonl")
	for _, p := range []string{inside, outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n, errs := RemoveMirrorFiles(mirror, []string{inside, outside}, true); n != 1 || len(errs) > 0 {
		t.Fatalf("dry run = %d %v, want 1", n, errs)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("dry run removed %s: %v", inside, err)
	}
	if n, errs := RemoveMirrorFiles(mirror, []string{inside, outside}, false); n != 1 || len(errs) > 0 {
		t.Fatalf("remove = %d %v, want 1", n, errs)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Errorf("mirrored file survived: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("local transcript outside the mirror was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mirror, "box/pi/demo")); !os.IsNotExist(err) {
		t.Errorf("empty mirror directories were not cleaned up: %v", err)
	}
}
