package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Term es un agente (Claude Code, Codex…) con terminal viva en Orca.
type Term struct {
	Handle    string `json:"handle"`
	Title     string `json:"title"`
	Agent     string `json:"agent"`
	Worktree  string `json:"worktree"`
	Connected bool   `json:"connected"`
	Env       string `json:"env"`
}

func orcaRun(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args = append(args, "--json")
	out, err := exec.CommandContext(ctx, "orca", args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("orca %s: %v: %s", args[0], err, truncate(string(out), 200))
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// OrcaTerminals lista las terminales vivas que tienen un agente dentro.
func OrcaTerminals() ([]Term, error) {
	out, err := orcaRun(15*time.Second, "terminal", "list")
	if err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			Terminals []struct {
				Handle        string `json:"handle"`
				Title         string `json:"title"`
				AgentIdentity string `json:"agentIdentity"`
				WorktreePath  string `json:"worktreePath"`
				Connected     bool   `json:"connected"`
			} `json:"terminals"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	var ts []Term
	for _, t := range r.Result.Terminals {
		if t.AgentIdentity != "" {
			ts = append(ts, Term{t.Handle, t.Title, t.AgentIdentity, t.WorktreePath, t.Connected, ""})
		}
	}
	return ts, nil
}

func OrcaSend(handle, text string) error {
	_, err := orcaRun(30*time.Second, "terminal", "send", "--terminal", handle, "--text", text, "--enter")
	return err
}

func OrcaRead(handle string, lines int) (string, error) {
	out, err := orcaRun(15*time.Second, "terminal", "read", "--terminal", handle, "--limit", fmt.Sprint(lines))
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Terminal struct {
				Tail []string `json:"tail"`
			} `json:"terminal"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return "", err
	}
	return strings.Join(r.Result.Terminal.Tail, "\n"), nil
}
