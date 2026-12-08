// Package model defines the normalized session and event shapes every adapter produces.
package model

// Session describes one agent conversation found in a transcript file.
type Session struct {
	NativeID     string
	Kind         string // main, subagent, side
	ParentNative string
	Cwd          string
	Branch       string
	Title        string
	FirstPrompt  string
	StartedAt    string
	EndedAt      string
	Models       []string
}

// Event is one searchable entry. Seq is the 0-based line index in the source file,
// so it stays stable as append-only transcripts grow.
type Event struct {
	Seq      int
	EntryID  string
	ParentID string
	TS       string
	Kind     string // message, tool_call, tool_result, summary, task, note
	Role     string // user, assistant, tool, system
	Tool     string
	Text     string
	Off      int64 // byte offset of the raw line in the file
	Len      int   // byte length of the raw line
}

// Usage is one transcript-reported model call: the model that answered and the tokens it
// billed. CostUSD is the provider's own cost when the transcript records one; otherwise
// the cost report estimates it from pricing rates. Key is a stable id for the call (the
// message or response id), so repeated transcript lines for one call count once.
type Usage struct {
	Key        string
	Seq        int
	TS         string
	Model      string
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	CostUSD    *float64
}

// Parsed is one session plus its events and usage records.
type Parsed struct {
	Session Session
	Events  []Event
	Usage   []Usage
}
