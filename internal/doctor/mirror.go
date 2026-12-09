package doctor

import (
	"os"
	"path/filepath"

	"github.com/sfrieds3/silt/internal/config"
)

// checkMirror inspects the local mirror layout, not what is still on remote hosts.
// Retaining a transcript pruned by a remote is intentional, not staleness.
func checkMirror(c *config.Config) Check {
	remotes := map[string]config.Remote{}
	for _, r := range c.Remotes {
		if !r.Disable {
			remotes[r.Name] = r
		}
	}
	dirs, err := os.ReadDir(c.Mirror)
	if err != nil && !os.IsNotExist(err) {
		return Check{"mirror", Fail, err.Error()}
	}
	var problems issues
	for _, d := range dirs {
		r, active := remotes[d.Name()]
		p := filepath.Join(c.Mirror, d.Name())
		if !active {
			if d.IsDir() {
				problems.add("stale mirror directory %q (remote not enabled)", p)
			}
			continue
		}
		checkMirrorSources(p, r, &problems)
	}
	for _, r := range c.Remotes {
		if !r.Disable {
			checkRequiredMirrors(c.Mirror, r, &problems)
		}
	}
	return problems.check("mirror", "no stale mirror directories or missing required mirrors", "review `silt config show`; doctor does not remove mirrored transcripts")
}

func checkRequiredMirrors(root string, r config.Remote, problems *issues) {
	for _, s := range r.Sources {
		if s.Disable || s.Optional {
			continue
		}
		p := filepath.Join(root, r.Name, s.Name)
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			problems.add("mirror for %s/%s is missing; run `silt sync --remote %s`", r.Name, s.Name, r.Name)
		}
	}
}

func checkMirrorSources(root string, r config.Remote, problems *issues) {
	dirs, err := os.ReadDir(root)
	if err != nil {
		problems.add("%v", err)
		return
	}
	enabled := map[string]bool{}
	for _, s := range r.Sources {
		if !s.Disable {
			enabled[s.Name] = true
		}
	}
	for _, d := range dirs {
		p := filepath.Join(root, d.Name())
		switch {
		case !enabled[d.Name()] && d.IsDir():
			problems.add("stale mirror directory %q (source not enabled)", p)
		case enabled[d.Name()] && !d.IsDir():
			problems.add("mirror %q is not a directory the indexer can walk", p)
		}
	}
}
