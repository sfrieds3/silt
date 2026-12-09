package ci

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoFile(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{"..", ".."}, parts...)...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// CI must collect a coverage profile and publish the total so regressions are visible.
func TestWorkflowReportsCoverage(t *testing.T) {
	workflow := repoFile(t, ".github", "workflows", "ci.yml")
	for _, want := range []string{"scripts/coverage.sh", "actions/upload-artifact", "coverage.out"} {
		if !strings.Contains(workflow, want) {
			t.Errorf("ci.yml does not contain %q", want)
		}
	}
}

// The coverage script must print the total and append it to the GitHub step summary.
func TestCoverageScriptPrintsTotal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("coverage.sh requires bash")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	tmp := t.TempDir()
	fakeGo := filepath.Join(tmp, "go")
	fake := `#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == test ]]; then
  for arg in "$@"; do
    case $arg in
      -coverprofile=*) printf 'mode: atomic\n' > "${arg#-coverprofile=}" ;;
    esac
  done
  exit 0
fi
if [[ $1 == tool && $2 == cover ]]; then
  echo "total: (statements) 87.5%"
  exit 0
fi
echo "unexpected go invocation: $*" >&2
exit 1
`
	if err := os.WriteFile(fakeGo, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	summary := filepath.Join(tmp, "summary.md")
	profile := filepath.Join(tmp, "coverage.out")
	cmd := exec.Command(bash, filepath.Join("..", "..", "scripts", "coverage.sh"), profile)
	cmd.Env = append(os.Environ(),
		"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GITHUB_STEP_SUMMARY="+summary,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("coverage.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "87.5%") {
		t.Errorf("coverage.sh output = %q, want the coverage total", out)
	}
	if _, err := os.Stat(profile); err != nil {
		t.Errorf("coverage profile was not written: %v", err)
	}
	written, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "87.5%") {
		t.Errorf("step summary = %q, want the coverage total", written)
	}
}
