package skill

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := Install(io.Discard, "demo", []byte("one"), Options{}); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(home, ".agents/skills/demo/SKILL.md")
	if got := read(t, agents); got != "one" {
		t.Fatalf("installed %q", got)
	}

	// A differing copy stops the run before any target is written.
	if err := Install(io.Discard, "demo", []byte("two"), Options{All: true}); err == nil {
		t.Fatal("replaced without --overwrite")
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("wrote despite a refusal: %v", err)
	}

	if err := Install(io.Discard, "demo", []byte("two"), Options{All: true, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".agents/skills", ".claude/skills", ".pi/agent/skills"} {
		if got := read(t, filepath.Join(home, dir, "demo/SKILL.md")); got != "two" {
			t.Errorf("%s has %q", dir, got)
		}
	}
}

func TestInstallReplacesLinkNotItsTarget(t *testing.T) {
	home, checkout := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	source := filepath.Join(checkout, "SKILL.md")
	link := filepath.Join(home, ".agents/skills/demo")
	if err := os.WriteFile(source, []byte("dev"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	if err := Install(io.Discard, "demo", []byte("bundled"), Options{Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, source); got != "dev" {
		t.Errorf("wrote through the link: %q", got)
	}
	if got := read(t, filepath.Join(link, "SKILL.md")); got != "bundled" {
		t.Errorf("installed %q", got)
	}
}
