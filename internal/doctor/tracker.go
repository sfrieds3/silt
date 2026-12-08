package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var trackerRepo = regexp.MustCompile(`^(?:[A-Za-z0-9.-]+\.[A-Za-z]{2,}(?::[0-9]+)?/)?[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func checkTracker() Check {
	wd, err := os.Getwd()
	if err != nil {
		return Check{"tracker", Fail, err.Error()}
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return checkTrackerConfig(filepath.Join(dir, ".tdo", "config.json"))
		} else if !os.IsNotExist(err) {
			return Check{"tracker", Fail, err.Error()}
		}
		if dir == filepath.Dir(dir) {
			return Check{"tracker", Skip, "not in a Git checkout"}
		}
	}
}

// Validate the checkout's tracker config locally. Invoking tdo could open its own
// database or contact services, so approval, auth and delivery state stay in tdo.
func checkTrackerConfig(path string) Check {
	const name = "tracker"
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Check{name, Skip, "no .tdo/config.json in this checkout"}
	}
	if err != nil {
		return Check{name, Fail, err.Error()}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return Check{name, Fail, fmt.Sprintf("%s: %v", path, err)}
	}
	if doc == nil {
		return Check{name, Fail, fmt.Sprintf("%s: expected a JSON object", path)}
	}
	raw, ok := doc[name]
	if !ok {
		return Check{name, Skip, "no tracker configured in this checkout"}
	}
	var tracker *struct {
		Provider    *string  `json:"provider"`
		Repo        *string  `json:"repo"`
		Mode        *string  `json:"mode"`
		Tag         *string  `json:"tag"`
		Labels      []string `json:"labels"`
		CloseOnDone bool     `json:"closeOnDone"`
	}
	var problems issues
	switch err := json.Unmarshal(raw, &tracker); {
	case err != nil || tracker == nil:
		problems.add("%s: tracker must be an object with correctly typed fields", path)
	case tracker.Provider != nil && *tracker.Provider != "github":
		problems.add("%s: unsupported tracker provider %q", path, *tracker.Provider)
	case tracker.Mode != nil && *tracker.Mode != "manual" && *tracker.Mode != "auto-on-tag":
		problems.add("%s: unsupported tracker mode %q", path, *tracker.Mode)
	case tracker.Repo != nil && !trackerRepo.MatchString(strings.TrimSpace(*tracker.Repo)):
		problems.add("%s: tracker repo must be OWNER/REPO or HOST/OWNER/REPO", path)
	}
	return problems.check(name, path+" looks valid (use `tdo tracker status` for approval and delivery)", "see `tdo tracker status` for details")
}
