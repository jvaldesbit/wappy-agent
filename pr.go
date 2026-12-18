package main

// Operación "pr": revisar y aprobar Pull Requests de Bitbucket Cloud con la sesión de `bkt` de esta máquina.
//
// Seguridad: solo repos de la lista pr_repos del agent.json (vacía = operación desactivada). "approve" vuelve a
// comprobar aquí mismo los requisitos (builds en verde, sin tareas abiertas, PR abierto, no es del propio usuario),
// así que una central comprometida no puede aprobar un PR que no cumpla. Nunca fusiona.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var prRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)

type prReq struct {
	Action string `json:"action"` // info | approve
	Repo   string `json:"repo"`
	ID     int    `json:"id"`
}

type prInfo struct {
	Repo        string   `json:"repo"`
	ID          int      `json:"id"`
	Title       string   `json:"title"`
	Author      string   `json:"author"`
	State       string   `json:"state"`
	Draft       bool     `json:"draft"`
	Src         string   `json:"src"`
	Dst         string   `json:"dst"`
	Mine        bool     `json:"mine"`
	Approved    bool     `json:"approved"` // ya aprobado por este usuario
	Statuses    []string `json:"statuses"`
	Green       bool     `json:"green"`
	OpenTasks   int      `json:"openTasks"`
	Description string   `json:"description"`
	Diff        string   `json:"diff"`
	DiffCut     bool     `json:"diffCut"`
	Constit     string   `json:"constitution"`
	ClaudeMD    string   `json:"claudeMd"`
}

// bktBin localiza bkt: el servicio de systemd no siempre tiene ~/go/bin en el PATH.
func bktBin() string {
	if p, err := exec.LookPath("bkt"); err == nil {
		return p
	}
	if h, err := os.UserHomeDir(); err == nil {
		for _, d := range []string{"go/bin", ".local/bin", "bin"} {
			if p := filepath.Join(h, d, "bkt"); fileExists(p) {
				return p
			}
		}
	}
	return "bkt"
}

func fileExists(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }

func bkt(args ...string) ([]byte, error) {
	cmd := exec.Command(bktBin(), args...)
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.CombinedOutput(); close(done) }()
	select {
	case <-done:
		return out, err
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("bkt: tiempo agotado")
	}
}

func prCut(b []byte, n int) (string, bool) {
	s := strings.ToValidUTF8(string(b), "")
	if len(s) <= n {
		return s, false
	}
	return utf8Cut(s, n), true
}

func prGet(cfg agentCfg, r prReq) (*prInfo, error) {
	ws := cfg.PRWorkspace
	if ws == "" || !prRepoRe.MatchString(ws) {
		return nil, fmt.Errorf("pr_workspace no configurado")
	}
	if !prRepoRe.MatchString(r.Repo) || r.ID < 1 {
		return nil, fmt.Errorf("repo o PR inválido")
	}
	ok := false
	for _, x := range cfg.PRRepos {
		if x == r.Repo {
			ok = true
		}
	}
	if !ok {
		return nil, fmt.Errorf("el repo %q no está autorizado en pr_repos", r.Repo)
	}
	base := fmt.Sprintf("/repositories/%s/%s/pullrequests/%d", ws, r.Repo, r.ID)
	var pr struct {
		Title, State, Description string
		Draft                     bool
		Author                    struct{ Display_name, Uuid string }
		Source                    struct{ Branch struct{ Name string } }
		Destination               struct{ Branch struct{ Name string } }
		Participants              []struct {
			User     struct{ Uuid string }
			Approved bool
		}
	}
	b, err := bkt("api", base)
	if err != nil || json.Unmarshal(b, &pr) != nil || pr.Title == "" && pr.State == "" {
		return nil, fmt.Errorf("no pude leer el PR: %s %v", clipS(string(b), 160), err)
	}
	var me struct{ Uuid string }
	if b, err := bkt("api", "/user"); err != nil || json.Unmarshal(b, &me) != nil || me.Uuid == "" {
		return nil, fmt.Errorf("no pude identificar al usuario de bkt")
	}
	info := &prInfo{Repo: r.Repo, ID: r.ID, Title: pr.Title, Author: pr.Author.Display_name, State: pr.State, Draft: pr.Draft,
		Src: pr.Source.Branch.Name, Dst: pr.Destination.Branch.Name, Mine: pr.Author.Uuid == me.Uuid}
	info.Description, _ = prCut([]byte(pr.Description), 3000)
	for _, p := range pr.Participants {
		if p.User.Uuid == me.Uuid && p.Approved {
			info.Approved = true
		}
	}
	// estados de los builds / pipelines / Sonar
	var st struct {
		Values []struct{ Name, State string }
	}
	if b, err := bkt("api", base+"/statuses", "--param", "pagelen=50"); err == nil && json.Unmarshal(b, &st) == nil {
		info.Green = len(st.Values) > 0
		for _, s := range st.Values {
			info.Statuses = append(info.Statuses, s.Name+": "+s.State)
			if s.State != "SUCCESSFUL" {
				info.Green = false
			}
		}
	}
	var tk struct{ Values []struct{ State string } }
	if b, err := bkt("api", base+"/tasks", "--param", "pagelen=50"); err == nil && json.Unmarshal(b, &tk) == nil {
		for _, t := range tk.Values {
			if t.State != "RESOLVED" {
				info.OpenTasks++
			}
		}
	} else {
		info.OpenTasks = 99 // si no se pueden leer las tareas, se asume que hay abiertas
	}
	return info, nil
}

func RunPR(cfg agentCfg, text string) (string, error) {
	var r prReq
	if json.Unmarshal([]byte(text), &r) != nil {
		return "", fmt.Errorf("petición inválida")
	}
	info, err := prGet(cfg, r)
	if err != nil {
		return "", err
	}
	switch r.Action {
	case "info":
		base := fmt.Sprintf("/repositories/%s/%s", cfg.PRWorkspace, r.Repo)
		if b, err := bkt("api", base+fmt.Sprintf("/pullrequests/%d/diff", r.ID)); err == nil {
			info.Diff, info.DiffCut = prCut(b, 70000)
		}
		// la constitución y las guías del repo se leen de la rama destino (lo que el PR debe cumplir)
		if b, err := bkt("api", base+"/src/"+info.Dst+"/.specify/memory/constitution.md"); err == nil {
			info.Constit, _ = prCut(b, 24000)
		}
		if b, err := bkt("api", base+"/src/"+info.Dst+"/CLAUDE.md"); err == nil && !strings.Contains(string(b), `"type": "error"`) {
			info.ClaudeMD, _ = prCut(b, 12000)
		}
		if strings.Contains(info.Constit, `"type": "error"`) {
			info.Constit = ""
		}
		out, _ := json.Marshal(info)
		return string(out), nil
	case "approve":
		switch {
		case info.State != "OPEN" || info.Draft:
			return "", fmt.Errorf("el PR no está abierto (estado %s, borrador %v)", info.State, info.Draft)
		case info.Mine:
			return "", fmt.Errorf("el PR es del propio usuario")
		case !info.Green:
			return "", fmt.Errorf("los builds no están todos en verde: %s", strings.Join(info.Statuses, "; "))
		case info.OpenTasks > 0:
			return "", fmt.Errorf("hay tareas abiertas")
		case info.Approved:
			return "ya estaba aprobado", nil
		}
		b, err := bkt("api", "-X", "POST", fmt.Sprintf("/repositories/%s/%s/pullrequests/%d/approve", cfg.PRWorkspace, r.Repo, r.ID))
		if err != nil {
			return "", fmt.Errorf("no se pudo aprobar: %s", clipS(string(b), 200))
		}
		return "aprobado", nil
	}
	return "", fmt.Errorf("acción desconocida")
}

func clipS(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return utf8Cut(s, n) + "…"
	}
	return s
}
