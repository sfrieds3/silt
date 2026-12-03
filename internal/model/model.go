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

// Parsed is one session plus its events.
type Parsed struct {
	Session Session
	Events  []Event
}
