// Package sync mirrors remote transcripts locally with rsync over ssh. Mirrors are
// append-only copies; the indexer then treats them like local files.
package sync

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sfrieds3/silt/internal/config"
)

// Result describes one remote source sync.
type Result struct {
	Remote, Source, Dest string
	Err                  error
}

// Run rsyncs every enabled remote source (optionally only the named remote) into the mirror.
func Run(ctx context.Context, c *config.Config, only string, dryRun bool, log func(string, ...any)) []Result {
	var out []Result
	for _, r := range c.Remotes {
		if r.Disable || (only != "" && only != r.Name) {
			continue
		}
		for _, s := range r.Sources {
			if s.Disable {
				continue
			}
			dest := filepath.Join(c.Mirror, r.Name, s.Name)
			res := Result{Remote: r.Name, Source: s.Name, Dest: dest}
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

// Args builds the rsync invocation. Never --delete: a transcript pruned on the remote stays
// in the mirror, so history survives remote cleanup.
func Args(ssh string, s config.Source, dest string, dryRun bool) []string {
	root := strings.TrimSuffix(s.Root, "/")
	// Leave ~ for the remote shell to expand; rsync passes it through to the remote side.
	args := []string{"-a", "--prune-empty-dirs", "--partial", "--info=stats1", "-e", "ssh -o BatchMode=yes"}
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
