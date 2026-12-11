package main

import (
	_ "embed"
	"errors"
	"io"
)

//go:embed _silt
var zshCompletion string

func cmdCompletion(args []string, out io.Writer) error {
	const help = "usage: silt completion zsh"
	if len(args) == 1 {
		switch args[0] {
		case "zsh":
			_, err := io.WriteString(out, zshCompletion)
			return err
		case "-h", "--help":
			_, err := io.WriteString(out, help+"\n")
			return err
		}
	}
	return errors.New(help)
}
