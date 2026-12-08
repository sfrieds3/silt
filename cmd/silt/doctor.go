package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/sfrieds3/silt/internal/doctor"
)

func cmdDoctor(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	pos, err := parse(newFlags("doctor", &g), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("usage: silt doctor [--config PATH] [--index PATH] [--json]")
	}
	// Diagnose a missing SILT_CONFIG override instead of silently using defaults.
	if g.cfgPath == "" {
		g.cfgPath = os.Getenv("SILT_CONFIG")
	}
	c, cfgErr := loadCfg(g)
	checks := doctor.Run(ctx, c, cfgErr)
	failed := 0
	for _, check := range checks {
		if check.Status == doctor.Fail {
			failed++
		}
		if !g.json {
			if _, err := fmt.Fprintf(out, "%s %s: %s\n", check.Status, check.Name, check.Detail); err != nil {
				return err
			}
		}
	}
	if g.json {
		if err := writeJSON(out, checks); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("doctor: %d failed %s", failed, plural(failed, "check"))
	}
	return nil
}
