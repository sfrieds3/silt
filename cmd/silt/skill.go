package main

import (
	"errors"
	"flag"
	"io"

	"github.com/sfrieds3/silt/internal/skill"
	"github.com/sfrieds3/silt/skills"
)

func cmdSkill(args []string, out io.Writer) error {
	var opts skill.Options
	fs := flag.NewFlagSet("skill", flag.ContinueOnError)
	fs.BoolVar(&opts.Agents, "agents", false, "install in .agents/skills (default)")
	fs.BoolVar(&opts.Claude, "claude", false, "install in .claude/skills")
	fs.BoolVar(&opts.Pi, "pi", false, "install in Pi's skills folder")
	fs.BoolVar(&opts.All, "all", false, "install in all three")
	fs.BoolVar(&opts.Local, "local", false, "install in the current git repo, not home")
	fs.BoolVar(&opts.Overwrite, "overwrite", false, "replace a skill that differs")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("skill takes no arguments")
	}
	return skill.Install(out, "silt", skills.Skill, opts)
}
