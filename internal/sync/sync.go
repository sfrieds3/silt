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
	"strconv"
	"strings"
	"time"

	"github.com/google/shlex"
	"github.com/sfrieds3/silt/internal/config"
)

// Result describes one remote source sync.
type Result struct {
	Remote, Source, Dest string
	SSH                  string
	Skipped              bool // optional default location absent on the remote
	DryRun               bool
	Files                int   // transcripts rsync transferred
	Bytes                int64 // their total size
	Duration             time.Duration
	Command              []string
	Stdout, Stderr       string
	Err                  error
}

// State is the machine-readable outcome for --json.
func (r Result) State() string {
	switch {
	case r.Skipped:
		return "skipped"
	case r.Err != nil:
		return "failed"
	case r.Files == 0:
		return "up-to-date"
	case r.DryRun:
		return "would-sync"
	default:
		return "synced"
	}
}

// Summary is the short human label for the outcome.
func (r Result) Summary() string {
	switch r.State() {
	case "skipped":
		return "skipped: not on remote"
	case "failed":
		return "failed"
	case "up-to-date":
		return "up to date"
	case "would-sync":
		return "would sync"
	default:
		return "synced"
	}
}

// StderrTail returns the last few lines rsync wrote, for a failure report.
func (r Result) StderrTail() string {
	lines := strings.Split(strings.TrimRight(r.Stderr, "\n"), "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	var kept []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// Hint suggests the likely fix for a failed sync.
func (r Result) Hint() string {
	s := strings.ToLower(r.Stderr + " " + errText(r.Err))
	switch {
	case strings.Contains(s, "permission denied") || strings.Contains(s, "publickey") || strings.Contains(s, "batchmode"):
		return "ssh key auth failed; make sure your key is loaded and " + r.SSH + " accepts it (ssh runs with BatchMode=yes)"
	case strings.Contains(s, "could not resolve") || strings.Contains(s, "connection refused") ||
		strings.Contains(s, "timed out") || strings.Contains(s, "no route to host") || strings.Contains(s, "connection closed"):
		return r.SSH + " looks unreachable; check the host name, network, and VPN"
	case strings.Contains(s, "command not found") || strings.Contains(s, "rsync: not found"):
		return "rsync is not installed on " + r.SSH
	}
	return "check ssh access to " + r.SSH + " and that rsync is installed there"
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Options controls a sync run.
type Options struct {
	Only    string // sync only this remote
	DryRun  bool
	Verbose bool
	// Log receives verbose diagnostics (rsync command and raw output).
	Log func(string, ...any)
	// Progress, when set, is called before each rsync and returns a function that
	// stops the progress display. It is how the CLI shows a spinner on a TTY.
	Progress func(label string) (done func())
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
func Run(ctx context.Context, c *config.Config, opts Options) []Result {
	log := opts.Log
	if log == nil {
		log = func(string, ...any) {}
	}
	var out []Result
	for _, r := range c.Remotes {
		if r.Disable || (opts.Only != "" && opts.Only != r.Name) {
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
				out = append(out, Result{Remote: r.Name, Source: "*", SSH: r.SSH, Err: fmt.Errorf("cannot reach %s: %w", r.SSH, err), Stderr: errText(err)})
				continue
			}
			for _, p := range found {
				present[p] = true
			}
		}
		for _, s := range sources {
			start := time.Now()
			dest := filepath.Join(c.Mirror, r.Name, s.Name)
			res := Result{Remote: r.Name, Source: s.Name, Dest: dest, SSH: r.SSH, DryRun: opts.DryRun}
			if s.Optional && !present[s.Root] {
				res.Skipped = true
				res.Duration = time.Since(start)
				if opts.Verbose {
					log("sync %s/%s: %s not found there, skipping", r.Name, s.Name, s.Root)
				}
				out = append(out, res)
				continue
			}
			args := Args(r.SSH, s, dest, opts.DryRun)
			res.Command = append([]string{"rsync"}, args...)
			if opts.Verbose {
				log("sync %s/%s: %s", r.Name, s.Name, strings.Join(res.Command, " "))
			}
			if err := os.MkdirAll(dest, 0o700); err != nil {
				res.Err = err
				res.Duration = time.Since(start)
				out = append(out, res)
				continue
			}
			cmd := exec.CommandContext(ctx, "rsync", args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			done := func() {}
			if opts.Progress != nil {
				done = opts.Progress(r.Name + "/" + s.Name)
			}
			err := cmd.Run()
			done()
			res.Duration = time.Since(start)
			res.Stdout = stdout.String()
			res.Stderr = strings.TrimRight(stderr.String(), "\n")
			res.Files, res.Bytes = parseTransfers(res.Stdout)
			if err != nil {
				res.Err = fmt.Errorf("rsync: %w", err)
			}
			if opts.Verbose {
				if s := strings.TrimRight(res.Stdout, "\n"); s != "" {
					log("%s", s)
				}
				if res.Stderr != "" {
					log("%s", res.Stderr)
				}
			}
			out = append(out, res)
		}
	}
	return out
}

// parseTransfers sums the regular files in rsync's --out-format=%i|%l|%n output.
// New files itemize as >f+++++++++ and changed ones as >f.st……; directories and
// unchanged entries are ignored.
func parseTransfers(output string) (files int, bytes int64) {
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		item := parts[0]
		if len(item) < 2 || item[1] != 'f' || (item[0] != '>' && item[0] != 'c') {
			continue
		}
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			continue
		}
		files++
		bytes += n
	}
	return files, bytes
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

// RemoveMirrorFiles deletes mirrored transcript files under mirrorRoot, then removes
// directories left empty up to the root. Paths outside the mirror are ignored, so a
// local source transcript can never be deleted by mistake. With dryRun it only counts
// what would be removed. It returns the count and any per-file errors.
func RemoveMirrorFiles(mirrorRoot string, paths []string, dryRun bool) (int, []error) {
	root, err := filepath.Abs(mirrorRoot)
	if err != nil {
		return 0, []error{err}
	}
	removed := 0
	var errs []error
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue // not a mirrored file
		}
		if _, err := os.Lstat(abs); err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, err)
			}
			continue
		}
		if !dryRun {
			if err := os.Remove(abs); err != nil {
				errs = append(errs, err)
				continue
			}
			removeEmptyDirs(filepath.Dir(abs), root)
		}
		removed++
	}
	return removed, errs
}

// removeEmptyDirs removes dir and its parents while they are empty, stopping at root.
func removeEmptyDirs(dir, root string) {
	for {
		rel, err := filepath.Rel(root, dir)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return
		}
		if os.Remove(dir) != nil {
			return // not empty, or already gone
		}
		dir = filepath.Dir(dir)
	}
}

// Args builds the rsync invocation. Never --delete: a transcript pruned on the remote stays
// in the mirror, so history survives remote cleanup.
func Args(ssh string, s config.Source, dest string, dryRun bool) []string {
	root := strings.TrimSuffix(s.Root, "/")
	// A leading ~ is left for the remote side to expand.
	args := []string{"-a", "--prune-empty-dirs", "--partial", "--out-format=%i|%l|%n", "-e", SSHCommand()}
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
