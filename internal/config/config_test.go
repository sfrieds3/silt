package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/sync"
)

func TestLoadAndRemoteArgs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	os.WriteFile(p, []byte(`
host = "laptop"
mirror = "`+dir+`/mirror"
[[source]]
name = "demo"
adapter = "generic-jsonl"
root = "`+dir+`/logs"
fields = { text = "body" }

[[remote]]
name = "box"
ssh = "user@box.example.com"
  [[remote.source]]
  name = "pi"
  root = "~/.pi/agent/sessions"
  exclude = ["subagents"]
`), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "laptop" || len(c.Sources) != 1 || c.Sources[0].Include[0] != "*.jsonl" || c.Remotes[0].Sources[0].Adapter != "pi" {
		t.Fatalf("%+v", c)
	}
	args := strings.Join(sync.Args(c.Remotes[0].SSH, c.Remotes[0].Sources[0], "/m/box/pi", false), " ")
	for _, want := range []string{"--exclude subagents", "--include */", "--include *.jsonl", "user@box.example.com:~/.pi/agent/sessions/ /m/box/pi/"} {
		if !strings.Contains(args, want) {
			t.Errorf("rsync args %q missing %q", args, want)
		}
	}
	if strings.Contains(args, "--delete") {
		t.Error("sync must never delete mirrored history")
	}
}

func TestRejects(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"unknown key":     "bogus = 1",
		"bad adapter":     "[[source]]\nname=\"x\"\nadapter=\"nope\"\nroot=\"/tmp\"",
		"dup host":        "host=\"box\"\n[[remote]]\nname=\"box\"",
		"remote command":  "[[remote]]\nname=\"r\"\n[[remote.source]]\nname=\"c\"\nadapter=\"command\"\ncommand=[\"x\"]",
		"command no args": "[[source]]\nname=\"c\"\nadapter=\"command\"",
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".toml")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(p); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestExampleParses(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte(Example), 0o600)
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

func TestEnvExclude(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("[[source]]\nname=\"pi\"\nroot=\"/tmp/x\"\nexclude=[\"a\"]\n"), 0o600)
	t.Setenv("SILT_EXCLUDE", "sess-1, sess-2")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.Sources[0].Exclude, ","); got != "a,sess-1,sess-2" {
		t.Fatalf("exclude %q", got)
	}
}
