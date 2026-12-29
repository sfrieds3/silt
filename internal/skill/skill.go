// Package skill installs the agent skill bundled in the binary.
package skill

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Options picks where to install. With no target it is Agents.
type Options struct {
	Claude, Pi, Agents, All bool
	Local                   bool // the current git repo instead of home
	Overwrite               bool // replace a skill that differs
}

type install struct {
	dir, status string
}

// Install writes content as the SKILL.md of the skill called name. It checks
// every destination before writing to any.
func Install(out io.Writer, name string, content []byte, o Options) error {
	root, pi, err := roots(o.Local)
	if err != nil {
		return err
	}
	if !o.Claude && !o.Pi && !o.Agents && !o.All {
		o.Agents = true
	}
	var installs []install
	for _, t := range []struct {
		on  bool
		dir string
	}{{o.Agents, ".agents/skills"}, {o.Claude, ".claude/skills"}, {o.Pi, pi}} {
		if !t.on && !o.All {
			continue
		}
		dir := filepath.Join(root, t.dir, name)
		status, err := check(dir, content, o.Overwrite)
		if err != nil {
			return err
		}
		installs = append(installs, install{dir, status})
	}
	for _, i := range installs {
		if i.status != "already installed" {
			if err := write(i.dir, content); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "%s: %s\n", i.status, i.dir)
	}
	return nil
}

func roots(local bool) (root, pi string, err error) {
	if !local {
		root, err = os.UserHomeDir()
		return root, ".pi/agent/skills", err
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", "", errors.New("--local needs a git repository")
	}
	return strings.TrimSuffix(string(top), "\n"), ".pi/skills", nil
}

func check(dir string, content []byte, overwrite bool) (string, error) {
	_, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "installed", nil
	}
	if err != nil {
		return "", err
	}
	if old, err := os.ReadFile(filepath.Join(dir, "SKILL.md")); err == nil && bytes.Equal(old, content) {
		return "already installed", nil
	}
	if !overwrite {
		return "", fmt.Errorf("%s exists and differs; use --overwrite to replace it", dir)
	}
	return "updated", nil
}

// write replaces a link rather than writing through it, which could change the
// checkout it points into.
func write(dir string, content []byte) error {
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, "SKILL.md")
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(file, content, 0o644)
}
