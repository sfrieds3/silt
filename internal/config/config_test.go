package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if c.Host != "laptop" || len(c.Sources) != 1 || c.Sources[0].Include[0] != "*.jsonl" {
		t.Fatalf("%+v", c)
	}
	pi := findSource(t, c.Remotes[0].Sources, "pi")
	if pi.Adapter != "pi" || pi.Root != "~/.pi/agent/sessions" {
		t.Fatalf("remote pi %+v", pi)
	}
	args := strings.Join(sync.Args(c.Remotes[0].SSH, pi, "/m/box/pi", false), " ")
	for _, want := range []string{"--exclude subagents", "--include */", "--include *.jsonl", "user@box.example.com:~/.pi/agent/sessions/ /m/box/pi/"} {
		if !strings.Contains(args, want) {
			t.Errorf("rsync args %q missing %q", args, want)
		}
	}
	if strings.Contains(args, "--delete") {
		t.Error("sync must never delete mirrored history")
	}
}

func TestRemoteOnlyConfigKeepsLocalDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("[[remote]]\nname = \"box\"\n"), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if names(c.Sources) != "pi" {
		t.Fatalf("remote-only config should keep local defaults, got %q", names(c.Sources))
	}
}

func TestLocalDefaultsOptOut(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("defaults = false\n[[remote]]\nname = \"box\"\n"), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) != 0 {
		t.Fatalf("defaults=false should index no local sources: %+v", c.Sources)
	}
}

func TestExplicitSourcesReplaceDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(p, []byte("[[source]]\nname = \"demo\"\nadapter = \"generic-jsonl\"\nroot = \"/tmp/logs\"\n"), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if names(c.Sources) != "demo" {
		t.Fatalf("explicit sources should replace defaults: %q", names(c.Sources))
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

func TestPricingConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.toml")
	os.WriteFile(p, []byte(`
[[source]]
name = "pi"
root = "/tmp/x"
[[price]]
model = "demo-model"
input = 3.0
output = 15.0
cache_read = 0.3
cache_write = 3.75
`), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Pricing) != 1 || c.Pricing[0].Model != "demo-model" || c.Pricing[0].Output != 15 {
		t.Fatalf("pricing %+v", c.Pricing)
	}
	for name, body := range map[string]string{
		"missing model": "[[price]]\ninput = 1\n",
		"negative rate": "[[price]]\nmodel = \"m\"\ninput = -1\n",
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".toml")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(p); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestRefreshInterval(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want time.Duration
		bad  bool
	}{
		"default":  {body: "", want: 30 * time.Second},
		"custom":   {body: "refresh_interval = \"5m\"\n", want: 5 * time.Minute},
		"zero":     {body: "refresh_interval = \"0s\"\n", want: 0},
		"invalid":  {body: "refresh_interval = \"soon\"\n", bad: true},
		"negative": {body: "refresh_interval = \"-1s\"\n", bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.toml")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(p)
			if tc.bad {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := c.RefreshEvery(); got != tc.want {
				t.Fatalf("RefreshEvery() = %v, want %v", got, tc.want)
			}
		})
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

func findSource(t *testing.T, ss []Source, name string) Source {
	t.Helper()
	for _, s := range ss {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no source %q in %+v", name, ss)
	return Source{}
}

func names(ss []Source) string {
	var n []string
	for _, s := range ss {
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func TestRemoteDefaults(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.toml")
	os.WriteFile(p, []byte(`
host = "laptop"
[[remote]]
name = "bare"

[[remote]]
name = "custom"
ssh = "user@custom.example.com"
  [[remote.source]]
  name = "pi"
  root = "/srv/pi-sessions"
  exclude = ["scratch"]
  [[remote.source]]
  name = "codex"
  disable = true
  [[remote.source]]
  name = "demo-agent"
  adapter = "generic-jsonl"
  root = "~/.demo-agent/logs"

[[remote]]
name = "only"
defaults = false
  [[remote.source]]
  name = "claude"
  adapter = "claude-code"
  root = "~/.claude/projects"
`), 0o600)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	bare, custom, only := c.Remotes[0], c.Remotes[1], c.Remotes[2]

	if bare.SSH != "bare" || names(bare.Sources) != "pi,pi-side,pi-sub,claude,codex" {
		t.Fatalf("bare remote: ssh=%q sources=%s", bare.SSH, names(bare.Sources))
	}
	for _, s := range bare.Sources {
		if !s.Optional || !strings.HasPrefix(s.Root, "~/") {
			t.Fatalf("defaults must be optional and home-relative (unexpanded): %+v", s)
		}
	}
	if sub := findSource(t, bare.Sources, "pi-sub"); sub.Include[0] != "session.jsonl" {
		t.Fatalf("pi-sub include %v", sub.Include)
	}

	if names(custom.Sources) != "pi,pi-side,pi-sub,claude,codex,demo-agent" {
		t.Fatalf("custom sources %s", names(custom.Sources))
	}
	pi := findSource(t, custom.Sources, "pi")
	if pi.Root != "/srv/pi-sessions" || pi.Optional || pi.Adapter != "pi" || strings.Join(pi.Exclude, ",") != "scratch" {
		t.Fatalf("overridden pi %+v", pi)
	}
	if !findSource(t, custom.Sources, "codex").Disable || !findSource(t, custom.Sources, "claude").Optional {
		t.Fatal("codex should be disabled, claude still an optional default")
	}
	if d := findSource(t, custom.Sources, "demo-agent"); d.Optional || d.Adapter != "generic-jsonl" {
		t.Fatalf("extra source %+v", d)
	}

	if names(only.Sources) != "claude" || only.Sources[0].Optional {
		t.Fatalf("defaults=false: %+v", only.Sources)
	}
}
