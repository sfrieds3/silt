// Package config loads ~/.config/silt/config.toml. With no file, silt indexes the default
// local locations of Pi, Claude Code, and Codex that exist.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/sfrieds3/silt/internal/adapter"
	"github.com/sfrieds3/silt/internal/pricing"
)

// Source is one place transcripts come from.
type Source struct {
	Name    string            `toml:"name"`
	Adapter string            `toml:"adapter"`
	Root    string            `toml:"root"`    // directory walked recursively
	Include []string          `toml:"include"` // globs relative to root; default *.jsonl
	Exclude []string          `toml:"exclude"` // globs relative to root to skip
	Command []string          `toml:"command"` // adapter=command: run this, read normalized NDJSON from stdout
	Fields  map[string]string `toml:"fields"`  // adapter=generic-jsonl field map
	Disable bool              `toml:"disable"`

	// Optional marks a built-in default location on a remote: sync skips it when the
	// directory does not exist there instead of failing.
	Optional bool `toml:"-"`
}

// Remote is another machine whose transcripts are mirrored with rsync over ssh.
type Remote struct {
	Name    string   `toml:"name"` // host label stored in the index
	SSH     string   `toml:"ssh"`  // ssh destination, e.g. user@box or an ~/.ssh/config alias
	Sources []Source `toml:"source"`
	Disable bool     `toml:"disable"`
	// Defaults (default true) syncs the built-in Pi, Claude Code, and Codex locations that exist
	// on the remote. A [[remote.source]] with a default's name overrides only that default.
	Defaults *bool `toml:"defaults"`
}

// Config is the whole file.
type Config struct {
	Index    string         `toml:"index"`    // index db path
	Mirror   string         `toml:"mirror"`   // where remote transcripts are mirrored
	Host     string         `toml:"host"`     // label for this machine; default short hostname
	Redact   []string       `toml:"redact"`   // extra regexes to redact at ingest
	Pricing  []pricing.Rate `toml:"price"`    // USD per million tokens, overriding built-in estimates
	Defaults *bool          `toml:"defaults"` // index built-in local sources when no [[source]] is set (default true)
	// RefreshInterval throttles `mcp --refresh` re-indexing, e.g. "30s" (default)
	// or "0s" to re-index before every tool call.
	RefreshInterval string   `toml:"refresh_interval"`
	Sources         []Source `toml:"source"`
	Remotes         []Remote `toml:"remote"`

	path         string
	explicit     bool
	refreshEvery time.Duration
}

// DefaultPath is $XDG_CONFIG_HOME/silt/config.toml.
func DefaultPath() string {
	if p := os.Getenv("SILT_CONFIG"); p != "" {
		return p
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home(), ".config")
	}
	return filepath.Join(base, "silt", "config.toml")
}

// Load reads path (or the default). A missing default file yields built-in sources.
func Load(path string) (*Config, error) {
	explicit := path != ""
	if path == "" {
		path = DefaultPath()
	}
	c := &Config{path: path}
	if b, err := os.ReadFile(path); err == nil {
		md, err := toml.Decode(string(b), c)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if und := md.Undecoded(); len(und) > 0 {
			return nil, fmt.Errorf("%s: unknown keys %v", path, und)
		}
		c.explicit = true
	} else if explicit || !os.IsNotExist(err) {
		return nil, err
	}
	// A config that only adds remotes (or other settings) must not stop indexing this
	// machine: fall back to the built-in local sources whenever no [[source]] is
	// configured. An explicit local list still replaces the defaults, and
	// defaults = false opts out.
	if len(c.Sources) == 0 && (c.Defaults == nil || *c.Defaults) {
		c.Sources = Defaults()
	}
	return c, c.finish()
}

// Path is the config file location (which may not exist).
func (c *Config) Path() string { return c.path }

// RefreshEvery is the parsed refresh_interval: how often `mcp --refresh` may re-index.
// Zero means no throttle.
func (c *Config) RefreshEvery() time.Duration { return c.refreshEvery }

// FromFile reports whether a config file was read.
func (c *Config) FromFile() bool { return c.explicit }

// DefaultCandidates are the well-known transcript locations, whether or not they exist here.
// Roots are home-relative (~/...) so they mean the same thing on any machine.
func DefaultCandidates() []Source {
	return []Source{
		{Name: "pi", Adapter: "pi", Root: "~/.pi/agent/sessions"},
		{Name: "pi-side", Adapter: "pi", Root: "~/.pi/agent/side-sessions"},
		{Name: "pi-sub", Adapter: "pi", Root: "~/.pi/scratch/subagents", Include: []string{"session.jsonl"}},
		{Name: "claude", Adapter: "claude-code", Root: "~/.claude/projects"},
		{Name: "codex", Adapter: "codex", Root: "~/.codex/sessions"},
	}
}

// Defaults are the well-known transcript locations that exist on this machine.
func Defaults() []Source {
	var out []Source
	for _, s := range DefaultCandidates() {
		if st, err := os.Stat(Expand(s.Root)); err == nil && st.IsDir() {
			out = append(out, s)
		}
	}
	return out
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (c *Config) finish() error {
	if c.Host == "" {
		h, _ := os.Hostname()
		c.Host = strings.ToLower(strings.SplitN(h, ".", 2)[0])
		if c.Host == "" {
			c.Host = "local"
		}
	}
	if c.Index == "" {
		c.Index = os.Getenv("SILT_INDEX")
	}
	c.Index = Expand(c.Index)
	if c.Mirror == "" {
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home(), ".local", "share")
		}
		c.Mirror = filepath.Join(base, "silt", "mirror")
	}
	c.Mirror = Expand(c.Mirror)
	for _, r := range c.Redact {
		if _, err := regexp.Compile(r); err != nil {
			return fmt.Errorf("redact %q: %w", r, err)
		}
	}
	for _, p := range c.Pricing {
		if strings.TrimSpace(p.Model) == "" {
			return fmt.Errorf("price: model is required")
		}
		if p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheWrite < 0 {
			return fmt.Errorf("price %s: rates must be >= 0", p.Model)
		}
	}
	if c.RefreshInterval == "" {
		c.RefreshInterval = "30s"
	}
	d, err := time.ParseDuration(c.RefreshInterval)
	if err != nil || d < 0 {
		return fmt.Errorf("refresh_interval %q: want a non-negative duration like 30s", c.RefreshInterval)
	}
	c.refreshEvery = d
	// SILT_EXCLUDE (comma-separated globs) is appended to every source's
	// exclude list, e.g. to build an eval index that omits the sessions where answers were written.
	var extra []string
	for _, x := range strings.Split(os.Getenv("SILT_EXCLUDE"), ",") {
		if x = strings.TrimSpace(x); x != "" {
			extra = append(extra, x)
		}
	}
	for i := range c.Sources {
		c.Sources[i].Exclude = append(c.Sources[i].Exclude, extra...)
	}
	seen := map[string]bool{}
	for i := range c.Sources {
		if err := checkSource(&c.Sources[i], seen, true); err != nil {
			return err
		}
	}
	hosts := map[string]bool{c.Host: true}
	for i := range c.Remotes {
		r := &c.Remotes[i]
		if !nameRE.MatchString(r.Name) || hosts[r.Name] {
			return fmt.Errorf("remote name %q must be unique and match %s", r.Name, nameRE)
		}
		hosts[r.Name] = true
		if r.SSH == "" {
			r.SSH = r.Name
		}
		if r.Defaults == nil || *r.Defaults {
			r.Sources = withDefaults(r.Sources)
		}
		rs := map[string]bool{}
		for j := range r.Sources {
			s := &r.Sources[j]
			if s.Adapter == "command" {
				return fmt.Errorf("remote %s source %s: command sources are local only", r.Name, s.Name)
			}
			s.Exclude = append(s.Exclude, extra...)
			if err := checkSource(s, rs, false); err != nil {
				return fmt.Errorf("remote %s: %w", r.Name, err)
			}
		}
	}
	return nil
}

// withDefaults merges the built-in candidates into a remote's explicit sources. An explicit
// source named like a default overrides it field by field (root, include, exclude, adapter,
// disable); a default whose root is not overridden stays Optional. Other explicit sources
// are kept as given, after the defaults.
func withDefaults(explicit []Source) []Source {
	byName := map[string]int{}
	for i, s := range explicit {
		byName[s.Name] = i
	}
	used := map[int]bool{}
	var out []Source
	for _, d := range DefaultCandidates() {
		d.Optional = true
		if i, ok := byName[d.Name]; ok {
			used[i] = true
			o := explicit[i]
			if o.Root != "" {
				d.Root, d.Optional = o.Root, false
			}
			if o.Adapter != "" {
				d.Adapter = o.Adapter
			}
			if len(o.Include) > 0 {
				d.Include = o.Include
			}
			if len(o.Exclude) > 0 {
				d.Exclude = append(d.Exclude, o.Exclude...)
			}
			if o.Fields != nil {
				d.Fields = o.Fields
			}
			d.Disable = o.Disable
		}
		out = append(out, d)
	}
	for i, s := range explicit {
		if !used[i] {
			out = append(out, s)
		}
	}
	return out
}

func checkSource(s *Source, seen map[string]bool, local bool) error {
	if s.Adapter == "" {
		s.Adapter = s.Name
	}
	if !nameRE.MatchString(s.Name) || seen[s.Name] {
		return fmt.Errorf("source name %q must be unique and match %s", s.Name, nameRE)
	}
	seen[s.Name] = true
	if s.Adapter == "command" {
		if len(s.Command) == 0 {
			return fmt.Errorf("source %s: adapter command needs command = [...]", s.Name)
		}
		_, err := adapter.NewGeneric(s.Fields)
		return err
	}
	if _, err := adapter.New(s.Adapter, adapter.Options{Fields: s.Fields}); err != nil {
		return fmt.Errorf("source %s: %w", s.Name, err)
	}
	if s.Root == "" {
		return fmt.Errorf("source %s: root is required", s.Name)
	}
	if local {
		s.Root = Expand(s.Root)
	}
	if len(s.Include) == 0 {
		s.Include = []string{"*.jsonl"}
	}
	for _, g := range append(append([]string{}, s.Include...), s.Exclude...) {
		if _, err := filepath.Match(g, "x"); err != nil {
			return fmt.Errorf("source %s: bad glob %q", s.Name, g)
		}
	}
	return nil
}

// Expand replaces a leading ~ and environment variables.
func Expand(p string) string {
	if p == "" {
		return p
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = filepath.Join(home(), p[1:])
	}
	return os.ExpandEnv(p)
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// Example is written by `silt config init`.
const Example = `# silt indexes the local sources below plus any [[remote]] hosts. Delete a
# [[source]] to stop indexing it, or set defaults = false to index no local
# sources at all; with no [[source]] entries, silt indexes whichever built-in
# locations exist.

# index = "~/.local/share/silt/index.db"
# mirror = "~/.local/share/silt/mirror"   # rsync target for [[remote]] transcripts
# host = "laptop"                         # label for this machine (default: short hostname)
# redact = ['(?i)internal-token-[a-z0-9]+'] # extra secret patterns, on top of built-ins
# refresh_interval = "30s"                # mcp --refresh re-indexes at most this often; "0s" = every call

# Optional price overrides for the cost report, in USD per million tokens. Model is a prefix,
# so "claude-sonnet" covers every sonnet variant. Unlisted models still count tokens but
# contribute no estimated spend.
# [[price]]
# model = "demo-model"
# input = 3.0
# output = 15.0
# cache_read = 0.3
# cache_write = 3.75

[[source]]
name = "pi"
adapter = "pi"
root = "~/.pi/agent/sessions"

[[source]]
name = "pi-sub"              # Pi subagent runs
adapter = "pi"
root = "~/.pi/scratch/subagents"
include = ["session.jsonl"]

[[source]]
name = "claude"
adapter = "claude-code"
root = "~/.claude/projects"

[[source]]
name = "codex"
adapter = "codex"
root = "~/.codex/sessions"

# Any JSONL transcript, mapping dotted field paths:
# [[source]]
# name = "demo-agent"
# adapter = "generic-jsonl"
# root = "~/.demo-agent/logs"
# include = ["*.jsonl"]
# fields = { session = "session_id", ts = "time", role = "message.role", text = "message.content" }

# Anything else: a command that prints normalized NDJSON
# ({"session","ts","role","text","tool","kind","cwd","title"} per line) to stdout.
# [[source]]
# name = "shell"
# adapter = "command"
# command = ["demo-export", "--ndjson"]

# Another machine, mirrored with rsync over ssh by ` + "`silt sync`" + `. With no
# [[remote.source]], it syncs whichever default Pi/Claude Code/Codex locations exist there.
# [[remote]]
# name = "box"            # host label in the index
# ssh = "user@box"        # ssh destination (default: name)
# # defaults = false      # sync only the [[remote.source]] entries below
#
#   # Override one default by name (others still apply):
#   [[remote.source]]
#   name = "pi"
#   root = "/srv/agent/pi-sessions"
#
#   # Skip one default:
#   [[remote.source]]
#   name = "codex"
#   disable = true
#
#   # Add a non-default location:
#   [[remote.source]]
#   name = "demo-agent"
#   adapter = "generic-jsonl"
#   root = "~/.demo-agent/logs"
`
