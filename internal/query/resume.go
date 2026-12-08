package query

import (
	"context"
	"fmt"
	"strings"
	"unicode"
)

// ResumeInfo describes how to reopen one indexed session in its agent.
type ResumeInfo struct {
	Session string `json:"session"`
	Source  string `json:"source"`
	Agent   string `json:"agent,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Command string `json:"command,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Resume maps a session back to the agent that wrote it and the command that
// reopens it. Source names are user-chosen, so the agent is inferred from the
// name's words (pi, claude, codex); an unrecognized source explains itself.
func (q Q) Resume(ctx context.Context, session string) (*ResumeInfo, error) {
	id, err := q.resolve(ctx, session)
	if err != nil {
		return nil, err
	}
	var source, nativeID, cwd, file string
	if err := q.DB.QueryRowContext(ctx, `SELECT source, native_id, coalesce(cwd,''), file FROM sessions WHERE id=?`, id).
		Scan(&source, &nativeID, &cwd, &file); err != nil {
		return nil, err
	}
	info := &ResumeInfo{Session: id, Source: source, Cwd: cwd}
	agent := AgentForSource(source)
	if agent == "" {
		info.Note = fmt.Sprintf("no resume command known for source %q; transcript: %s", source, file)
		return info, nil
	}
	info.Agent = agent
	info.Command = ResumeCommand(agent, nativeID)
	return info, nil
}

// AgentForSource maps a silt source name to the agent CLI that wrote it. It
// matches whole words of the name, so "pi", "pi-side", "claude-code", and
// "codex" all identify their agent.
func AgentForSource(source string) string {
	for _, w := range strings.FieldsFunc(strings.ToLower(source), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		switch w {
		case "pi", "claude", "codex":
			return w
		}
	}
	return ""
}

// ResumeCommand is the shell command that reopens nativeID in agent, or "" when
// the agent has no known resume support.
func ResumeCommand(agent, nativeID string) string {
	if nativeID == "" {
		return ""
	}
	switch agent {
	case "pi":
		return "pi --session " + ShellArg(nativeID)
	case "claude":
		return "claude --resume " + ShellArg(nativeID)
	case "codex":
		return "codex resume " + ShellArg(nativeID)
	}
	return ""
}

// ShellArg quotes s for a POSIX shell only when it contains unsafe characters.
func ShellArg(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("@%_+=:,./-", r) {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}
