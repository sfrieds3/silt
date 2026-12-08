// Package pricing turns token counts into an estimated spend. Transcripts sometimes carry
// the provider's own cost, but most record only tokens, so rates are matched by model name.
package pricing

import "strings"

// Rate is a model's price in USD per million tokens. Model is a prefix: "claude-sonnet"
// matches "claude-sonnet-4-5" and "anthropic/claude-sonnet-4". The longest matching prefix
// wins, and a user-supplied rate beats a built-in one with the same prefix.
type Rate struct {
	Model      string  `toml:"model" json:"model"`
	Input      float64 `toml:"input" json:"input"`
	Output     float64 `toml:"output" json:"output"`
	CacheRead  float64 `toml:"cache_read" json:"cache_read"`
	CacheWrite float64 `toml:"cache_write" json:"cache_write"`
}

// Cost estimates spend for one usage record.
func (r Rate) Cost(input, output, cacheRead, cacheWrite int64) float64 {
	return (float64(input)*r.Input + float64(output)*r.Output +
		float64(cacheRead)*r.CacheRead + float64(cacheWrite)*r.CacheWrite) / 1e6
}

// Defaults are rough public list prices for common model families, in USD per million
// tokens. They are only estimates: override them with [[price]] in the config.
var Defaults = []Rate{
	{Model: "claude-opus", Input: 15, Output: 75, CacheRead: 1.5, CacheWrite: 18.75},
	{Model: "claude-sonnet", Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	{Model: "claude-haiku", Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25},
	{Model: "gpt-5.4", Input: 2.5, Output: 15, CacheRead: 0.25},
	{Model: "gpt-5.3", Input: 1.75, Output: 14, CacheRead: 0.175},
	{Model: "gpt-5.2", Input: 1.75, Output: 14, CacheRead: 0.175},
	{Model: "gpt-5.1", Input: 1.25, Output: 10, CacheRead: 0.125},
	{Model: "gpt-5", Input: 1.25, Output: 10, CacheRead: 0.125},
	{Model: "gemini-2.5-pro", Input: 1.25, Output: 10, CacheRead: 0.31},
	{Model: "gemini-2.5-flash", Input: 0.3, Output: 2.5, CacheRead: 0.075},
}

// Lookup finds the rate with the longest prefix matching model, preferring extra (the
// user's config) over Defaults. Provider prefixes such as "anthropic/" are ignored.
func Lookup(model string, extra []Rate) (Rate, bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return Rate{}, false
	}
	candidates := []string{model}
	if i := strings.LastIndex(model, "/"); i >= 0 && i+1 < len(model) {
		candidates = append(candidates, model[i+1:])
	}
	var best Rate
	bestLen := -1
	found := false
	for _, list := range [][]Rate{Defaults, extra} {
		for _, r := range list {
			prefix := strings.ToLower(strings.TrimSpace(r.Model))
			if prefix == "" {
				continue
			}
			for _, c := range candidates {
				if strings.HasPrefix(c, prefix) && len(prefix) >= bestLen {
					best, bestLen, found = r, len(prefix), true
				}
			}
		}
	}
	return best, found
}
