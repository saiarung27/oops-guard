package hooks

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// Agents oops can hook into.
var Agents = []string{"claude", "codex", "cursor", "gemini"}

// hookInput covers the fields each agent sends. Claude Code and Codex
// send tool_input.command; Gemini CLI sends tool_input.command for
// run_shell_command; Cursor sends command and workspace_roots.
type hookInput struct {
	HookEventName  string   `json:"hook_event_name"`
	Cwd            string   `json:"cwd"`
	ToolName       string   `json:"tool_name"`
	Command        string   `json:"command"`
	WorkspaceRoots []string `json:"workspace_roots"`
	ToolInput      struct {
		Command string `json:"command"`
		DirPath string `json:"dir_path"`
	} `json:"tool_input"`
}

// ParseInput reads one hook payload.
func ParseInput(agent string, r io.Reader) (Input, error) {
	var h hookInput
	dec := json.NewDecoder(io.LimitReader(r, 16<<20))
	if err := dec.Decode(&h); err != nil {
		return Input{}, fmt.Errorf("couldn't read hook input: %w", err)
	}
	in := Input{Agent: agent, Cwd: h.Cwd}
	switch agent {
	case "cursor":
		in.Command = h.Command
		if in.Cwd == "" && len(h.WorkspaceRoots) > 0 {
			in.Cwd = h.WorkspaceRoots[0]
		}
	case "gemini":
		in.Command = h.ToolInput.Command
		if h.ToolInput.DirPath != "" {
			if filepath.IsAbs(h.ToolInput.DirPath) {
				in.Cwd = h.ToolInput.DirPath
			} else if in.Cwd != "" {
				in.Cwd = filepath.Join(in.Cwd, h.ToolInput.DirPath)
			}
		}
	default: // claude, codex
		in.Command = h.ToolInput.Command
	}
	if in.Command == "" {
		in.Command = h.Command
	}
	return in, nil
}

// Render writes the decision in the agent's format and returns the exit
// code the hook process should use. A Decision with no Action produces
// no opinion, so the agent's own permission settings still apply.
func Render(agent string, d Decision, w io.Writer) int {
	act := d.Action
	// Only Claude Code reliably supports "ask" today: Codex documents it
	// as unsupported, and Cursor's is unreliable in some modes. For those
	// agents, block and tell the model to get the human's go-ahead.
	if act == "ask" && agent != "claude" {
		act = "deny"
		d.Reason += " Blocked by oopsguard: ask the user to run this command themselves if they want it"
		if len(d.Settings) > 0 {
			d.Reason += ", or to set " + strings.Join(d.Settings, " and ") + " for this session"
		}
		d.Reason += "."
	}
	enc := json.NewEncoder(w)
	switch agent {
	case "claude", "codex":
		if act == "" {
			return 0
		}
		_ = enc.Encode(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       act,
			"permissionDecisionReason": d.Reason,
		}})
	case "cursor":
		if act == "" {
			return 0
		}
		_ = enc.Encode(map[string]any{"permission": act, "user_message": d.Reason, "agent_message": d.Reason})
	case "gemini":
		if act == "" {
			fmt.Fprintln(w, "{}")
			return 0
		}
		_ = enc.Encode(map[string]any{"decision": "deny", "reason": d.Reason})
	}
	return 0
}
