// Package sync mirrors remote transcripts locally with rsync over ssh. Mirrors are
// append-only copies; the indexer then treats them like local files.
package sync

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/google/shlex"
	"github.com/sfrieds3/silt/internal/config"
)

// Result describes one remote source sync.
type Result struct {
	Remote, Source, Dest string
	Skipped              bool // optional default location absent on the remote
	Err                  error
}

// SSHCommand is the remote shell for probes and rsync: $SILT_SSH, else ssh in batch mode.
func SSHCommand() string {
	if s := strings.TrimSpace(os.Getenv("SILT_SSH")); s != "" {
		return s
	}
	return "ssh -o BatchMode=yes"
}

// Run rsyncs every enabled remote source (optionally only the named remote) into the mirror.
// Optional (built-in default) sources are first probed with one ssh call per remote and
// skipped when their directory does not exist there.
func Run(ctx context.Context, c *config.Config, only string, dryRun bool, log func(string, ...any)) []Result {
	var out []Result
	for _, r := range c.Remotes {
		if r.Disable || (only != "" && only != r.Name) {
			continue
		}
		var sources []config.Source
		var optional []string
		for _, s := range r.Sources {
			if s.Disable {
				continue
			}
			sources = append(sources, s)
			if s.Optional {
				optional = append(optional, s.Root)
			}
		}
		present := map[string]bool{}
		if len(optional) > 0 {
			found, err := Probe(ctx, r.SSH, optional)
			if err != nil {
				// One failure for the whole remote: it is unreachable, so every source would fail alike.
				out = append(out, Result{Remote: r.Name, Source: "*", Err: fmt.Errorf("cannot reach %s: %w", r.SSH, err)})
				continue
			}
			for _, p := range found {
				present[p] = true
			}
		}
		for _, s := range sources {
			dest := filepath.Join(c.Mirror, r.Name, s.Name)
			res := Result{Remote: r.Name, Source: s.Name, Dest: dest}
			if s.Optional && !present[s.Root] {
				res.Skipped = true
				log("sync %s/%s: %s not found there, skipping", r.Name, s.Name, s.Root)
				out = append(out, res)
				continue
			}
			args := Args(r.SSH, s, dest, dryRun)
			log("sync %s/%s: rsync %s", r.Name, s.Name, strings.Join(args, " "))
			if err := os.MkdirAll(dest, 0o700); err != nil {
				res.Err = err
			} else {
				cmd := exec.CommandContext(ctx, "rsync", args...)
				cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
				if err := cmd.Run(); err != nil {
					res.Err = fmt.Errorf("rsync: %w", err)
				}
			}
			out = append(out, res)
		}
	}
	return out
}

// Probe returns which of roots are directories on the remote, in one ssh round trip.
func Probe(ctx context.Context, dest string, roots []string) ([]string, error) {
	argv, err := shlex.Split(SSHCommand())
	if err != nil || len(argv) == 0 {
		return nil, fmt.Errorf("bad SILT_SSH %q", SSHCommand())
	}
	var script strings.Builder
	for i, r := range roots {
		fmt.Fprintf(&script, "[ -d %s ] && echo %d\n", remotePath(r), i)
	}
	script.WriteString("exit 0\n")
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], dest, "sh -c "+shellQuote(script.String()))...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var found []string
	for _, line := range strings.Fields(string(stdout)) {
		var i int
		if _, err := fmt.Sscan(line, &i); err == nil && i >= 0 && i < len(roots) {
			found = append(found, roots[i])
		}
	}
	return found, nil
}

// remotePath quotes a path for the remote shell, leaving a leading ~/ to expand to $HOME there.
func remotePath(p string) string {
	if p == "~" {
		return `"$HOME"`
	}
	if strings.HasPrefix(p, "~/") {
		return `"$HOME"/` + shellQuote(p[2:])
	}
	return shellQuote(p)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Args builds the rsync invocation. Never --delete: a transcript pruned on the remote stays
// in the mirror, so history survives remote cleanup.
func Args(ssh string, s config.Source, dest string, dryRun bool) []string {
	root := strings.TrimSuffix(s.Root, "/")
	// A leading ~ is left for the remote side to expand.
	args := []string{"-a", "--prune-empty-dirs", "--partial", "--info=stats1", "-e", SSHCommand()}
	if dryRun {
		args = append(args, "--dry-run")
	}
	for _, x := range s.Exclude {
		args = append(args, "--exclude", x)
	}
	args = append(args, "--include", "*/")
	for _, g := range s.Include {
		args = append(args, "--include", g)
	}
	args = append(args, "--exclude", "*", ssh+":"+root+"/", dest+"/")
	return args
}
