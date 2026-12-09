// Package doctor diagnoses an existing index and its inputs without repairing them.
package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/store"
)

const (
	Pass = "PASS"
	Fail = "FAIL"
	Skip = "SKIP"
)

// Check is the outcome of one diagnostic. Skipped checks are not counted as failures.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Run checks the resolved config or reports its load error alongside other checks.
func Run(ctx context.Context, c *config.Config, cfgErr error) []Check {
	var checks []Check
	if cfgErr != nil {
		checks = append(checks, Check{"config", Fail, fmt.Sprintf("%v; see `silt config show`", cfgErr)})
		for _, name := range []string{"lock", "schema", "events_fts", "files", "mirror"} {
			checks = append(checks, Check{name, Skip, "could not load silt config"})
		}
	} else {
		targets := ingest.Targets(c)
		checks = append(checks, checkConfig(c))
		checks = append(checks, checkIndex(ctx, c.Index, targets)...)
		checks = append(checks, checkMirror(c))
	}
	return append(checks, checkTracker())
}

func checkConfig(c *config.Config) Check {
	var problems issues
	for _, s := range c.Sources {
		if s.Disable {
			continue
		}
		if s.Adapter == "command" {
			if _, err := exec.LookPath(config.Expand(s.Command[0])); err != nil {
				problems.add("source %s: %v", s.Name, err)
			}
			continue
		}
		st, err := os.Lstat(s.Root)
		if err != nil {
			problems.add("source %s: %v", s.Name, err)
		} else if !st.IsDir() {
			problems.add("source %s: %q is not a directory the indexer can walk", s.Name, s.Root)
		}
	}
	detail := "built-in defaults"
	if c.FromFile() {
		detail = c.Path()
	}
	return problems.check("config", detail, "fix or disable the affected source")
}

func checkIndex(ctx context.Context, path string, targets []ingest.Target) []Check {
	lockErr := store.CheckLock(path)
	lock := outcome("lock", "no active index writer", "retry when indexing has finished", lockErr)
	fts := Check{"events_fts", Skip, "schema check did not pass"}
	files := Check{"files", Skip, "schema check did not pass"}
	s, err := store.OpenReadOnly(path)
	if err != nil {
		return []Check{lock, {"schema", Fail, err.Error()}, fts, files}
	}
	defer s.Close()
	version, err := s.CheckSchemaVersion(ctx)
	schema := outcome("schema", fmt.Sprintf("version %s at %s", version, path), "run `silt index` to initialize or upgrade the cache", err)
	if err == nil && lockErr == nil {
		fts = outcome("events_fts", "inverted index agrees with events", "retry if busy; if corrupt, rebuild the index from transcripts", s.CheckFTS(ctx))
		files = checkFiles(ctx, s.DB, targets)
	} else if err == nil {
		fts.Detail = "index writer lock is not clear"
		files.Detail = fts.Detail
	}
	return []Check{lock, schema, fts, files}
}

func outcome(name, success, hint string, err error) Check {
	if err != nil {
		return Check{name, Fail, fmt.Sprintf("%v; %s", err, hint)}
	}
	return Check{name, Pass, success}
}

// issues keeps output bounded even if an entire source has drifted.
type issues struct {
	count   int
	samples []string
}

func (i *issues) add(format string, args ...any) {
	i.count++
	if len(i.samples) < 5 {
		i.samples = append(i.samples, fmt.Sprintf(format, args...))
	}
}

func (i issues) check(name, success, hint string) Check {
	if i.count == 0 {
		return Check{name, Pass, success}
	}
	if more := i.count - len(i.samples); more > 0 {
		i.samples = append(i.samples, fmt.Sprintf("%d more", more))
	}
	return Check{name, Fail, strings.Join(i.samples, "; ") + "; " + hint}
}
