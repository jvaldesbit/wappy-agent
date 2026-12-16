package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var toolRe = regexp.MustCompile(`^mcp__[A-Za-z0-9_.-]+(__[A-Za-z0-9_.*-]+)?$`)

// RunClaude ejecuta `claude -p` en esta máquina con SOLO las herramientas MCP indicadas.
// Las herramientas de sistema (Bash, escritura de ficheros…) están siempre prohibidas, así que
// una central comprometida no puede usar esta operación para ejecutar comandos en el equipo.
func RunClaude(prompt string, tools []string, secs int) (string, error) {
	if len(tools) == 0 || len(tools) > 30 {
		return "", fmt.Errorf("herramientas inválidas")
	}
	for _, t := range tools {
		if !toolRe.MatchString(t) {
			return "", fmt.Errorf("herramienta no permitida: %q (solo mcp__*)", t)
		}
	}
	if secs <= 0 || secs > 600 {
		secs = 240
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("no encuentro «claude» en el PATH de esta máquina")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(secs)*time.Second)
	defer cancel()
	dir, _ := os.MkdirTemp("", "wappy-claude-")
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, bin, "-p", "--output-format", "json",
		"--allowedTools", strings.Join(tools, ","),
		"--disallowedTools", "Bash,Write,Edit,NotebookEdit,WebFetch,WebSearch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	var out, eb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &eb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(eb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("claude: %s", truncate(msg, 300))
	}
	return out.String(), nil
}
