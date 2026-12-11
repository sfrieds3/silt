package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestCompletionZsh(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"completion", "zsh"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "#compdef silt\n") {
		t.Fatal("completion script does not register silt with compinit")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed; skipping syntax check")
	}
	cmd := exec.CommandContext(t.Context(), zsh, "-fn")
	cmd.Stdin = bytes.NewReader(out.Bytes())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid Zsh completion script: %v\n%s", err, output)
	}

	cmd = exec.CommandContext(t.Context(), zsh, "-fc", `
		autoload -Uz compinit && compinit -D
		source /dev/stdin
		[[ $_comps[silt] == _silt ]] || exit 1
		_describe() { [[ ${subcommands[(I)completion:*]} != 0 ]]; }
		words=(silt '') CURRENT=2 _silt
	`)
	cmd.Stdin = &out
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sourcing Zsh completion failed: %v\n%s", err, output)
	}
}

func TestCompletionUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"bash"}, {"zsh", "extra"}} {
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"completion"}, args...), &out)
		if err == nil || !strings.Contains(err.Error(), "silt completion zsh") || out.Len() != 0 {
			t.Errorf("completion %v: expected usage error and empty stdout; got %v and %q", args, err, out.String())
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"completion", "--help"}, &out); err != nil || !strings.Contains(out.String(), "silt completion zsh") {
		t.Errorf("completion --help: got %v and %q", err, out.String())
	}
}
