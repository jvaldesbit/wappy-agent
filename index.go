package main

// Índice local de búsqueda (SQLite FTS5) sobre las sesiones de Claude y las carpetas elegidas.
// El texto nunca sale de este equipo salvo los pocos fragmentos que devuelve la operación «recall»:
// la central solo puede BUSCAR, no recorrer el disco. Antes de indexar se redactan credenciales.

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var indexMu sync.Mutex

func indexPath() string {
	d, _ := os.UserHomeDir()
	return filepath.Join(d, ".local", "share", "wappy", "index.db")
}

type indexRoot struct{ Path, Source string } // Source: session | file

// indexRoots: sesiones de Claude, ~/projects, Documentos y Descargas (en WSL, las de Windows).
func indexRoots() []indexRoot {
	home, _ := os.UserHomeDir()
	var out []indexRoot
	add := func(p, src string) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			if st, err := os.Stat(r); err == nil && st.IsDir() {
				out = append(out, indexRoot{r, src})
			}
		}
	}
	add(filepath.Join(home, ".claude", "projects"), "session")
	add(filepath.Join(home, "projects"), "file")
	add(filepath.Join(home, "Documents"), "file")
	if dl, err := filepath.EvalSymlinks(filepath.Join(home, "Downloads")); err == nil {
		add(dl, "file")
		add(filepath.Join(filepath.Dir(dl), "Documents"), "file") // Documentos de Windows
	}
	seen := map[string]bool{}
	var uniq []indexRoot
	for _, r := range out {
		if !seen[r.Path] {
			seen[r.Path] = true
			uniq = append(uniq, r)
		}
	}
	return uniq
}

var skipDirs = map[string]bool{"node_modules": true, ".git": true, "dist": true, "build": true, "vendor": true, "venv": true, ".venv": true,
	"__pycache__": true, "target": true, ".terraform": true, ".next": true, ".cache": true, "coverage": true, ".idea": true, ".vscode": true, "site-packages": true}
var textExt = map[string]bool{".md": true, ".txt": true, ".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".yaml": true, ".yml": true,
	".tf": true, ".sql": true, ".sh": true, ".toml": true, ".csv": true, ".rst": true, ".html": true, ".java": true, ".cs": true, ".json": true, ".docx": true}
var secretName = regexp.MustCompile(`(?i)(^\.env|credential|secret|password|passwd|\.pem$|\.key$|id_rsa|id_ed25519|\.tfstate|\.p12$|\.pfx$|token|keystore|\.kdbx$|^key )`)

var redactors = []*regexp.Regexp{
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`(?i)aws_secret_access_key\s*[=:]\s*\S+`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{5,}`),
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{20,}`),
	regexp.MustCompile(`\b(sk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`(?i)(password|passwd|pwd|secret|api[_-]?key|client[_-]?secret|token)\s*["']?\s*[:=]\s*["']?[^\s"',;]{6,}`),
	regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`), // blobs largos tipo claves/base64
}

func redact(s string) string {
	for _, r := range redactors {
		s = r.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}

func openIndex() (*sql.DB, error) {
	_ = os.MkdirAll(filepath.Dir(indexPath()), 0o700)
	db, err := sql.Open("sqlite", indexPath()+"?_pragma=busy_timeout(8000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS files(path TEXT PRIMARY KEY, mtime INTEGER, size INTEGER)`,
		`CREATE TABLE IF NOT EXISTS docs(id INTEGER PRIMARY KEY, path TEXT, source TEXT, project TEXT, ts TEXT, content TEXT)`,
		`CREATE INDEX IF NOT EXISTS docs_path ON docs(path)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS docs_fts USING fts5(content, content='docs', content_rowid='id', tokenize='unicode61 remove_diacritics 2')`,
		`CREATE TRIGGER IF NOT EXISTS docs_ai AFTER INSERT ON docs BEGIN INSERT INTO docs_fts(rowid, content) VALUES (new.id, new.content); END`,
		`CREATE TRIGGER IF NOT EXISTS docs_ad AFTER DELETE ON docs BEGIN INSERT INTO docs_fts(docs_fts, rowid, content) VALUES('delete', old.id, old.content); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			return nil, err
		}
	}
	_ = os.Chmod(indexPath(), 0o600)
	return db, nil
}

func chunkText(s string, max int) []string {
	var out []string
	for len(s) > 0 {
		if len(s) <= max {
			out = append(out, s)
			break
		}
		cut := strings.LastIndex(s[:max], "\n")
		if cut < max/2 {
			cut = max
			for cut < len(s) && cut > 0 && s[cut]&0xC0 == 0x80 { // no partir un carácter UTF-8
				cut--
			}
		}
		out = append(out, s[:cut])
		s = strings.TrimLeft(s[cut:], "\n")
	}
	return out
}

// utf8Cut recorta a n bytes como máximo sin partir un carácter.
func utf8Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

var reminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// sessionChunks extrae solo el texto conversacional (sin salidas de herramientas ni razonamiento).
func sessionChunks(path string) (chunks []string, first string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cur strings.Builder
	flush := func() {
		if t := strings.TrimSpace(cur.String()); len(t) > 40 {
			chunks = append(chunks, t)
		}
		cur.Reset()
	}
	for _, ln := range bytes.Split(b, []byte("\n")) {
		if len(ln) == 0 {
			continue
		}
		var m struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(ln, &m) != nil || (m.Type != "user" && m.Type != "assistant") {
			continue
		}
		var text string
		var s string
		if json.Unmarshal(m.Message.Content, &s) == nil {
			text = s
		} else {
			var parts []struct{ Type, Text string }
			if json.Unmarshal(m.Message.Content, &parts) == nil {
				for _, p := range parts {
					if p.Type == "text" {
						text += p.Text + "\n"
					}
				}
			}
		}
		text = strings.TrimSpace(reminderRe.ReplaceAllString(text, ""))
		if text == "" || strings.HasPrefix(text, "<command-") || strings.HasPrefix(text, "Caveat:") {
			continue
		}
		text = utf8Cut(text, 6000)
		if first == "" {
			first = m.Timestamp
		}
		who := "Usuario"
		if m.Type == "assistant" {
			who = "Claude"
		}
		line := who + ": " + redact(text) + "\n"
		if cur.Len()+len(line) > 1600 {
			flush()
		}
		cur.WriteString(line)
	}
	flush()
	return
}

func docxText(path string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return ""
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				return ""
			}
			defer rc.Close()
			b, _ := io.ReadAll(io.LimitReader(rc, 8<<20))
			s := regexp.MustCompile(`</w:p>`).ReplaceAllString(string(b), "\n")
			return regexp.MustCompile(`<[^>]+>`).ReplaceAllString(s, "")
		}
	}
	return ""
}

func projectOf(root indexRoot, path string) string {
	rel, _ := filepath.Rel(root.Path, path)
	parts := strings.Split(rel, string(filepath.Separator))
	if root.Source == "session" {
		n := parts[0] // /home/x/projects/app/api → -home-x-projects-app-api
		if i := strings.Index(n, "-projects-"); i >= 0 {
			n = n[i+len("-projects-"):]
		}
		return strings.Trim(n, "-")
	}
	base := filepath.Base(root.Path)
	if len(parts) > 1 {
		return base + "/" + parts[0]
	}
	return base
}

// RunIndex actualiza el índice de forma incremental (solo archivos nuevos o modificados).
func RunIndex(logf func(string, ...any)) error {
	indexMu.Lock()
	defer indexMu.Unlock()
	db, err := openIndex()
	if err != nil {
		return err
	}
	defer db.Close()
	seen := map[string]bool{}
	var added, skipped int
	for _, root := range indexRoots() {
		_ = filepath.WalkDir(root.Path, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if p != root.Path && (skipDirs[name] || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(name))
			if root.Source == "session" {
				// las ejecuciones de wappy (claude -p) guardan texto de Teams de terceros: nunca se indexan
				if ext != ".jsonl" || strings.Contains(p, "wappy-claude") || strings.Contains(p, "-srv-wappy") {
					return nil
				}
			} else if !textExt[ext] || secretName.MatchString(name) {
				return nil
			}
			st, err := d.Info()
			if err != nil || st.Size() == 0 || (root.Source == "file" && ext != ".docx" && st.Size() > 400<<10) || st.Size() > 200<<20 {
				return nil
			}
			seen[p] = true
			var om, os_ int64
			_ = db.QueryRow(`SELECT mtime,size FROM files WHERE path=?`, p).Scan(&om, &os_)
			if om == st.ModTime().Unix() && os_ == st.Size() {
				skipped++
				return nil
			}
			var chunks []string
			ts := st.ModTime().Format(time.RFC3339)
			if root.Source == "session" {
				var first string
				chunks, first = sessionChunks(p)
				if first != "" {
					ts = first
				}
			} else {
				var txt string
				if ext == ".docx" {
					txt = docxText(p)
				} else if b, err := os.ReadFile(p); err == nil && !bytes.Contains(b[:min(len(b), 2000)], []byte{0}) {
					txt = string(b)
				}
				if txt = strings.TrimSpace(redact(txt)); txt != "" {
					chunks = chunkText(txt, 1500)
					if len(chunks) > 120 {
						chunks = chunks[:120]
					}
				}
			}
			tx, err := db.Begin()
			if err != nil {
				return nil
			}
			_, _ = tx.Exec(`DELETE FROM docs WHERE path=?`, p)
			proj := projectOf(root, p)
			for _, c := range chunks {
				c = strings.ToValidUTF8(c, "")
				_, _ = tx.Exec(`INSERT INTO docs(path,source,project,ts,content) VALUES(?,?,?,?,?)`, p, root.Source, proj, ts, c)
			}
			_, _ = tx.Exec(`INSERT OR REPLACE INTO files(path,mtime,size) VALUES(?,?,?)`, p, st.ModTime().Unix(), st.Size())
			_ = tx.Commit()
			added++
			if logf != nil && added%200 == 0 {
				logf("índice: %d archivos procesados…", added)
			}
			return nil
		})
	}
	// elimina lo que ya no existe
	rows, _ := db.Query(`SELECT path FROM files`)
	var gone []string
	for rows != nil && rows.Next() {
		var p string
		_ = rows.Scan(&p)
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	if rows != nil {
		rows.Close()
	}
	for _, p := range gone {
		_, _ = db.Exec(`DELETE FROM docs WHERE path=?`, p)
		_, _ = db.Exec(`DELETE FROM files WHERE path=?`, p)
	}
	if logf != nil {
		logf("índice listo: %d actualizados, %d sin cambios, %d eliminados", added, skipped, len(gone))
	}
	return nil
}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`que los las del una uno por con para como pero esto esta este esos esas más mas muy ese eso hay son fue ser sus nos les todo todos sobre entre cuando donde quien cual cada desde hasta ya sí si no te me se le la el en de y a o u es lo al un the and for with that this from have has are was not you your can will hola gracias favor puedes puede podemos revisa reviso revisar`) {
		stop[w] = true
	}
}

type Snippet struct {
	Source  string `json:"source"`
	Project string `json:"project"`
	Path    string `json:"path"`
	When    string `json:"when"`
	Text    string `json:"text"`
}

// Recall busca los fragmentos más relevantes para una consulta. Devuelve JSON.
func Recall(query string) (string, error) {
	if len(query) > 800 {
		query = query[:800]
	}
	var terms []string
	seen := map[string]bool{}
	for _, w := range regexp.MustCompile(`[\p{L}\p{N}_-]{3,}`).FindAllString(strings.ToLower(query), -1) {
		if !stop[w] && !seen[w] {
			seen[w] = true
			terms = append(terms, `"`+strings.ReplaceAll(w, `"`, "")+`"`)
		}
	}
	if len(terms) == 0 {
		return "[]", nil
	}
	if len(terms) > 14 {
		terms = terms[:14]
	}
	db, err := openIndex()
	if err != nil {
		return "", err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT d.source,d.project,d.path,d.ts,d.content FROM docs_fts f JOIN docs d ON d.id=f.rowid
		WHERE docs_fts MATCH ? ORDER BY bm25(docs_fts) LIMIT 40`, strings.Join(terms, " OR "))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var out []Snippet
	perPath := map[string]int{}
	for rows.Next() {
		var s Snippet
		var ts string
		if rows.Scan(&s.Source, &s.Project, &s.Path, &ts, &s.Text) != nil {
			continue
		}
		if perPath[s.Path] >= 2 {
			continue
		}
		perPath[s.Path]++
		if len(ts) >= 10 {
			s.When = ts[:10]
		}
		if len(s.Text) > 700 {
			s.Text = utf8Cut(s.Text, 700) + "…"
		}
		s.Text = strings.ToValidUTF8(s.Text, "")
		out = append(out, s)
		if len(out) == 8 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return false })
	b, _ := json.Marshal(out)
	return string(b), nil
}

func indexLoop() {
	time.Sleep(20 * time.Second)
	for {
		if err := RunIndex(log.Printf); err != nil {
			log.Printf("índice: %v", err)
		}
		time.Sleep(30 * time.Minute)
	}
}

func indexStats() string {
	db, err := openIndex()
	if err != nil {
		return err.Error()
	}
	defer db.Close()
	var f, d int
	_ = db.QueryRow(`SELECT count(*) FROM files`).Scan(&f)
	_ = db.QueryRow(`SELECT count(*) FROM docs`).Scan(&d)
	return fmt.Sprintf("%d archivos · %d fragmentos", f, d)
}
