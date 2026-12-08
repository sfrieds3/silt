package sync

import (
	"context"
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
	res := Run(context.Background(), c, "", false, func(f string, a ...any) { logs = append(logs, f) })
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
	Run(context.Background(), c, "", false, func(string, ...any) {})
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
	res := Run(context.Background(), c, "", false, func(string, ...any) {})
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
