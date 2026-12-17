// wappy: cliente de máquina. Se empareja con una central wappy y le entrega los mensajes a los agentes
// locales (Orca → Claude Code…). Solo hace conexiones SALIENTES: no abre ningún puerto.
//
//	wappy agent --server URL --pair CODIGO --name EQUIPO   empareja (una vez)
//	wappy agent                                            corre el cliente
//	wappy reply --dest ID [--from NOMBRE] "texto"          un agente contesta al dueño
//	wappy notify [--source X] "texto"                      aviso al dueño
//	wappy event  [--dest ID] [--source X] "texto"          despierta a un destino
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var version = "dev"

var httpc = &http.Client{Timeout: 30 * time.Second}

type job struct {
	ID     string   `json:"id"`
	Op     string   `json:"op"` // send | read | claude
	Handle string   `json:"handle"`
	Text   string   `json:"text,omitempty"`
	Lines  int      `json:"lines,omitempty"`
	Tools  []string `json:"tools,omitempty"`
	Secs   int      `json:"secs,omitempty"`
	Model  string   `json:"model,omitempty"`
}
type jobResult struct {
	ID   string `json:"id"`
	OK   bool   `json:"ok"`
	Err  string `json:"err,omitempty"`
	Text string `json:"text,omitempty"`
}

type agentCfg struct {
	Server string `json:"server"`
	Token  string `json:"token"`
	Name   string `json:"name"`
	// Operación "pr" (opcional): workspace de Bitbucket Cloud y repos autorizados. Vacío = desactivada.
	PRWorkspace string   `json:"pr_workspace,omitempty"`
	PRRepos     []string `json:"pr_repos,omitempty"`
}

func agentCfgPath() string {
	d, _ := os.UserConfigDir()
	return filepath.Join(d, "wappy", "agent.json")
}

func loadAgentCfg() (c agentCfg, ok bool) {
	b, err := os.ReadFile(agentCfgPath())
	if err != nil || json.Unmarshal(b, &c) != nil || c.Server == "" || c.Token == "" {
		return c, false
	}
	return c, true
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "version", "--version":
		fmt.Println("wappy-agent", version)
	case "agent":
		agentMain(os.Args[2:])
	case "pr": // wappy-agent pr info <repo> <n>  (solo lectura; aprobar solo lo hace la central)
		if len(os.Args) != 5 || os.Args[2] != "info" {
			log.Fatal("uso: wappy-agent pr info <repo> <n>")
		}
		var cfg agentCfg
		b, _ := os.ReadFile(agentCfgPath())
		_ = json.Unmarshal(b, &cfg)
		n := 0
		fmt.Sscan(os.Args[4], &n)
		t, err := RunPR(cfg, fmt.Sprintf(`{"action":"info","repo":%q,"id":%d}`, os.Args[3], n))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(t)
	case "index":
		if err := RunIndex(func(f string, a ...any) { fmt.Printf(f+"\n", a...) }); err != nil {
			log.Fatal(err)
		}
		fmt.Println(indexStats())
	case "search":
		out, err := Recall(strings.Join(os.Args[2:], " "))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(out)
	case "reply", "notify", "event":
		cli(os.Args[1], os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `uso:
  wappy agent --server https://central --pair CODIGO --name EQUIPO   (emparejar, una vez)
  wappy agent                                                        (correr el cliente)
  wappy reply --dest <id> [--from <nombre>] "texto"
  wappy notify [--source <x>] "texto"
  wappy event [--dest <id>] [--source <x>] "texto"`)
	os.Exit(2)
}

func agentMain(args []string) {
	var server, code, name string
	for i := 0; i < len(args); i++ {
		next := func() string {
			if i+1 >= len(args) {
				log.Fatalf("falta el valor de %s", args[i])
			}
			i++
			return args[i]
		}
		switch args[i] {
		case "--server":
			server = next()
		case "--pair":
			code = next()
		case "--name":
			name = next()
		}
	}
	if code != "" {
		pair(server, code, name)
		return
	}
	cfg, ok := loadAgentCfg()
	if !ok {
		log.Fatal("sin emparejar: wappy agent --server <url> --pair <código> --name <equipo>")
	}
	run(cfg)
}

func pair(server, code, name string) {
	if server == "" || name == "" {
		log.Fatal("uso: wappy agent --server https://central --pair CODIGO --name EQUIPO")
	}
	server = strings.TrimRight(server, "/")
	if !strings.HasPrefix(server, "https://") && !strings.HasPrefix(server, "http://127.") && !strings.HasPrefix(server, "http://localhost") {
		log.Fatal("por seguridad el servidor debe ser https://")
	}
	b, _ := json.Marshal(map[string]string{"code": code, "name": name})
	r, err := httpc.Post(server+"/api/agent/pair", "application/json", strings.NewReader(string(b)))
	if err != nil {
		log.Fatal(err)
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if r.StatusCode != 200 {
		log.Fatalf("emparejamiento rechazado: %s", strings.TrimSpace(string(body)))
	}
	var out struct{ Token string }
	if json.Unmarshal(body, &out) != nil || out.Token == "" {
		log.Fatal("respuesta inesperada de la central")
	}
	_ = os.MkdirAll(filepath.Dir(agentCfgPath()), 0o700)
	cb, _ := json.Marshal(agentCfg{Server: server, Token: out.Token, Name: name})
	if err := os.WriteFile(agentCfgPath(), cb, 0o600); err != nil {
		log.Fatal(err)
	}
	fmt.Println("emparejado. Configuración en", agentCfgPath(), "— ahora ejecuta: wappy agent")
}

// Tope de trabajos simultáneos: 3 pesados (con herramientas o revisión de PR) y 6 ligeros.
var heavy, light = make(chan struct{}, 3), make(chan struct{}, 6)

func run(cfg agentCfg) {
	go indexLoop()
	log.Printf("wappy-agent %s · «%s» → %s", version, cfg.Name, cfg.Server)
	poll := &http.Client{Timeout: 40 * time.Second}
	call := func(c *http.Client, method, path string, body any) ([]byte, int, error) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		}
		req, _ := http.NewRequest(method, cfg.Server+path, rd)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return b, resp.StatusCode, nil
	}
	// inventario cada 15 s (también es el latido)
	go func() {
		for {
			ts, err := OrcaTerminals()
			if err != nil {
				ts = nil
				log.Printf("orca: %v", err)
			}
			if _, st, err := call(httpc, "POST", "/api/agent/hello", map[string]any{"terminals": ts}); err != nil || st >= 300 {
				log.Printf("hello: %v %d", err, st)
			}
			time.Sleep(15 * time.Second)
		}
	}()
	backoff := time.Second
	for {
		b, st, err := call(poll, "GET", "/api/agent/poll", nil)
		if err != nil || st >= 300 {
			if st == 401 {
				log.Fatal("la central ya no reconoce este equipo: vuelve a emparejar")
			}
			log.Printf("poll: %v %d (reintento en %s)", err, st, backoff)
			time.Sleep(backoff)
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		var jobs []job
		_ = json.Unmarshal(b, &jobs)
		for _, j := range jobs {
			go func(j job) {
				res := jobResult{ID: j.ID, OK: true}
				switch j.Op {
				case "send":
					if err := OrcaSend(j.Handle, j.Text); err != nil {
						res.OK, res.Err = false, err.Error()
					}
				case "read":
					t, err := OrcaRead(j.Handle, j.Lines)
					res.Text = t
					if err != nil {
						res.OK, res.Err = false, err.Error()
					}
				case "recall":
					t, err := Recall(j.Text)
					res.Text = t
					if err != nil {
						res.OK, res.Err = false, err.Error()
					}
				case "pr":
					heavy <- struct{}{}
					t, err := RunPR(cfg, j.Text)
					<-heavy
					res.Text = t
					if err != nil {
						res.OK, res.Err = false, err.Error()
					}
				case "claude":
					// dos carriles: lo ligero (sin herramientas, p. ej. clasificar con un modelo barato) no espera a lo pesado
					lane := heavy
					if len(j.Tools) == 0 {
						lane = light
					}
					lane <- struct{}{}
					t, err := RunClaude(j.Text, j.Tools, j.Secs, j.Model)
					<-lane
					res.Text = t
					if err != nil {
						res.OK, res.Err = false, err.Error()
					}
				default:
					res.OK, res.Err = false, "operación desconocida"
				}
				_, _, _ = call(httpc, "POST", "/api/agent/result", res)
			}(j)
		}
	}
}

// cli: wappy reply|notify|event → central (con el token de esta máquina).
func cli(cmd string, rest []string) {
	cfg, ok := loadAgentCfg()
	if !ok {
		fmt.Fprintln(os.Stderr, "wappy: sin emparejar")
		os.Exit(1)
	}
	body := map[string]string{}
	var words []string
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "--dest", "--from", "--source":
			if i+1 < len(rest) {
				body[strings.TrimPrefix(rest[i], "--")] = rest[i+1]
				i++
			}
		default:
			words = append(words, rest[i])
		}
	}
	body["text"] = strings.Join(words, " ")
	if body["text"] == "" {
		if st, _ := os.Stdin.Stat(); st.Mode()&os.ModeCharDevice == 0 {
			b, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			body["text"] = strings.TrimSpace(string(b))
		}
	}
	if body["text"] == "" {
		usage()
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", cfg.Server+"/api/"+cmd, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpc.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wappy:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		m, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
		fmt.Fprintf(os.Stderr, "wappy: %d %s\n", resp.StatusCode, strings.TrimSpace(string(m)))
		os.Exit(1)
	}
	fmt.Println("enviado")
}
