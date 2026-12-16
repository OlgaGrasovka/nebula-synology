// nebula-webui: Nebula für Synology DSM 7.2+.
//
// Nebula läuft als Bibliothek im selben Prozess mit einem Userspace-Netzwerk-Stack (gVisor),
// braucht also weder TUN-Gerät noch CAP_NET_ADMIN. Dienste des NAS werden über
// Port-Weiterleitungen auf der Nebula-IP erreichbar gemacht.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const webuiVersion = "2.0.0"

//go:embed static
var staticFS embed.FS

type App struct {
	VarDir  string
	CfgDir  string
	UserCfg string
	PkiDir  string

	runner *Runner
	mon    *Monitor
	fwd    *Forwarder

	cfgMu sync.Mutex
}

func main() {
	port := flag.Int("port", 4243, "HTTP-Port der Web-Oberfläche")
	bind := flag.String("bind", "0.0.0.0", "Bind-Adresse")
	varDir := flag.String("vardir", "/var/packages/nebula/var", "Daten-Verzeichnis")
	showVersion := flag.Bool("version", false, "Version ausgeben")
	flag.Parse()

	app := NewApp(*varDir)
	if *showVersion {
		os.Stdout.WriteString("nebula-webui " + webuiVersion + ", Nebula " + app.NebulaVersion() + "\n")
		return
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort(*bind, strconv.Itoa(*port)),
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, os.Interrupt)
	go func() {
		s := <-sigs
		log.Printf("Signal %v – beende Nebula und Web-Oberfläche", s)
		app.runner.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	app.Boot()
	log.Printf("nebula-webui %s (Nebula %s, Userspace-Modus) hört auf %s", webuiVersion, app.NebulaVersion(), srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		app.runner.Stop()
		log.Fatalf("HTTP-Server: %v", err)
	}
}

func NewApp(varDir string) *App {
	a := &App{VarDir: varDir}
	a.CfgDir = filepath.Join(a.VarDir, "config")
	a.UserCfg = filepath.Join(a.CfgDir, "config.yml")
	a.PkiDir = filepath.Join(a.VarDir, "pki")
	for _, d := range []string{a.VarDir, a.CfgDir, a.PkiDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			log.Fatalf("kann Verzeichnis %s nicht anlegen: %v", d, err)
		}
	}
	// Relative Pfade in der config.yml (z. B. pki.cert: pki/host.crt) beziehen sich auf das Datenverzeichnis.
	_ = os.Chdir(a.VarDir)
	// Überbleibsel der alten Version (Debug-SSH) entfernen, sonst würde Nebula sie mitladen.
	_ = os.Remove(filepath.Join(a.CfgDir, "webui-sshd.yml"))

	a.runner = NewRunner(a)
	a.fwd = NewForwarder(a)
	a.mon = NewMonitor(a)
	return a
}

// Boot startet Nebula (falls gewünscht) und den Monitor.
func (a *App) Boot() {
	if a.runner.Autostart() && fileExists(a.UserCfg) {
		if err := a.runner.Start(); err != nil {
			log.Printf("Nebula-Start fehlgeschlagen: %v", err)
		}
	}
	go a.mon.Run()
}

// guard protokolliert ändernde Anfragen und verlangt für sie den Header X-Nebula-UI.
// Fremde Webseiten können diesen Header ohne CORS-Freigabe nicht setzen; so kann eine
// besuchte Seite nicht per verstecktem Formular eine Konfiguration installieren (CSRF).
func guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			log.Printf("%s %s von %s", r.Method, r.URL.Path, r.RemoteAddr)
			if r.Header.Get("X-Nebula-UI") == "" {
				errJSON(w, http.StatusForbidden, T("Anfrage abgelehnt (Header X-Nebula-UI fehlt).",
					"Request rejected (missing X-Nebula-UI header)."))
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

var (
	versionOnce sync.Once
	nebulaVer   string
)

// NebulaVersion liefert die eingebaute Nebula-Version aus den Build-Informationen.
func (a *App) NebulaVersion() string {
	versionOnce.Do(func() {
		nebulaVer = "unbekannt"
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, d := range bi.Deps {
				if d.Path == "github.com/slackhq/nebula" {
					nebulaVer = strings.TrimPrefix(d.Version, "v")
				}
			}
		}
	})
	return nebulaVer
}

// ---------------------------------------------------------------- Routen

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(staticFS, "static")
	mux.Handle("/", noCache(http.FileServer(http.FS(sub))))
	mux.HandleFunc("/api/status", a.handleStatus)
	mux.HandleFunc("/api/config", a.handleConfig)
	mux.HandleFunc("/api/config/test", a.handleConfigTest)
	mux.HandleFunc("/api/config/install", a.handleConfigInstall)
	mux.HandleFunc("/api/config/download", a.handleConfigDownload)
	mux.HandleFunc("/api/forwards", a.handleForwards)
	mux.HandleFunc("/api/pki", a.handlePki)
	mux.HandleFunc("/api/service/", a.handleService)
	mux.HandleFunc("/api/logs", a.handleLogs)
	return guard(mux)
}

func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func errJSON(w http.ResponseWriter, code int, msg Msg) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

var (
	msgPostOnly  = T("nur POST erlaubt", "POST only")
	msgBadMethod = T("Methode nicht erlaubt", "method not allowed")
	msgBadReq    = T("ungültige Anfrage: ", "invalid request: ")
)

// readJSONBody liest den JSON-Body einer POST-Anfrage. Bei einem Fehler ist die Antwort
// bereits geschrieben und das Ergebnis false.
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Method != http.MethodPost {
		errJSON(w, http.StatusMethodNotAllowed, msgPostOnly)
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err == nil {
		err = json.Unmarshal(body, v)
	}
	if err != nil {
		errJSON(w, http.StatusBadRequest, Wrap(msgBadReq, err))
		return false
	}
	return true
}

// ---------------------------------------------------------------- Status

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	snap := a.mon.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"webuiVersion":  webuiVersion,
		"nebulaVersion": a.NebulaVersion(),
		"service":       a.runner.Status(),
		"config":        a.readConfigInfo(),
		"self":          snap.Self,
		"lighthouses":   snap.Lighthouses,
		"hosts":         snap.Hosts,
		"forwards":      a.fwd.States(),
		"updatedAt":     snap.UpdatedAt,
	})
}

// ---------------------------------------------------------------- Konfiguration

type configReq struct {
	Config string `json:"config"`
}

func (a *App) handleConfig(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(a.UserCfg)
	resp := map[string]any{"exists": err == nil, "path": a.UserCfg, "config": string(b)}
	if st, err := os.Stat(a.UserCfg); err == nil {
		resp["modTime"] = st.ModTime()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleConfigDownload(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(a.UserCfg)
	if err != nil {
		http.Error(w, "keine Konfiguration installiert / no configuration installed", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="config.yml"`)
	_, _ = w.Write(b)
}

func (a *App) handleConfigTest(w http.ResponseWriter, r *http.Request) {
	var req configReq
	if !readJSONBody(w, r, &req) {
		return
	}
	cfg, notes := prepareConfig(req.Config)
	ok, out := a.testConfig(cfg)
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "output": out, "notes": notes})
}

func (a *App) handleConfigInstall(w http.ResponseWriter, r *http.Request) {
	var req configReq
	if !readJSONBody(w, r, &req) {
		return
	}
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()

	cfg, notes := prepareConfig(req.Config)
	ok, out := a.testConfig(cfg)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "output": out, "notes": notes,
			"error": T("Die Konfiguration ist fehlerhaft und wurde nicht installiert.",
				"The configuration is invalid and was not installed.")})
		return
	}
	if old, err := os.ReadFile(a.UserCfg); err == nil {
		_ = os.WriteFile(a.UserCfg+".bak", old, 0o600)
	}
	if err := writeFileAtomic(a.UserCfg, []byte(cfg), 0o600); err != nil {
		errJSON(w, http.StatusInternalServerError, Wrap(T("Schreiben fehlgeschlagen: ", "Could not write the file: "), err))
		return
	}
	a.runner.SetAutostart(true)
	err := a.runner.Restart()
	resp := map[string]any{"ok": err == nil, "output": out, "notes": notes}
	if err != nil {
		resp["error"] = Wrap(T("Installiert, aber der Start ist fehlgeschlagen: ", "Installed, but Nebula failed to start: "), err)
	}
	a.mon.Poke()
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------- Weiterleitungen

func (a *App) handleForwards(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"forwards": a.fwd.States()})
	case http.MethodPost:
		var req struct {
			Forwards []Forward `json:"forwards"`
		}
		if !readJSONBody(w, r, &req) {
			return
		}
		if err := a.fwd.SetRules(req.Forwards); err != nil {
			errJSON(w, http.StatusOK, AsMsg(err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "forwards": a.fwd.States()})
	default:
		errJSON(w, http.StatusMethodNotAllowed, msgBadMethod)
	}
}

// ---------------------------------------------------------------- PKI-Dateien

var pkiNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func (a *App) handlePki(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		entries, _ := os.ReadDir(a.PkiDir)
		files := []map[string]any{}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || e.IsDir() {
				continue
			}
			files = append(files, map[string]any{"name": e.Name(), "size": info.Size(), "modTime": info.ModTime()})
		}
		sort.Slice(files, func(i, j int) bool { return files[i]["name"].(string) < files[j]["name"].(string) })
		writeJSON(w, http.StatusOK, map[string]any{"dir": filepath.ToSlash(a.PkiDir), "files": files})
	case http.MethodPost:
		name := r.URL.Query().Get("name")
		ext := strings.ToLower(filepath.Ext(name))
		if !pkiNameRe.MatchString(name) || (ext != ".crt" && ext != ".key" && ext != ".pem") {
			errJSON(w, http.StatusBadRequest, T("Ungültiger Dateiname (erlaubt: .crt, .key, .pem).",
				"Invalid file name (allowed: .crt, .key, .pem)."))
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		if err != nil || !strings.Contains(string(body), "-----BEGIN ") {
			errJSON(w, http.StatusBadRequest, T("Keine PEM-Datei (erwartet „-----BEGIN …“).",
				"Not a PEM file (expected \"-----BEGIN …\")."))
			return
		}
		dst := filepath.Join(a.PkiDir, name)
		if err := writeFileAtomic(dst, body, 0o600); err != nil {
			errJSON(w, http.StatusInternalServerError, AsMsg(err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dst})
	case http.MethodDelete:
		name := r.URL.Query().Get("name")
		if !pkiNameRe.MatchString(name) {
			errJSON(w, http.StatusBadRequest, T("Ungültiger Dateiname.", "Invalid file name."))
			return
		}
		if err := os.Remove(filepath.Join(a.PkiDir, name)); err != nil {
			errJSON(w, http.StatusBadRequest, AsMsg(err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		errJSON(w, http.StatusMethodNotAllowed, msgBadMethod)
	}
}

// ---------------------------------------------------------------- Dienst & Logs

func (a *App) handleService(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		errJSON(w, http.StatusMethodNotAllowed, msgPostOnly)
		return
	}
	var err error
	switch strings.TrimPrefix(r.URL.Path, "/api/service/") {
	case "start":
		a.runner.SetAutostart(true)
		err = a.runner.Start()
	case "stop":
		a.runner.SetAutostart(false)
		a.runner.Stop()
	case "restart":
		a.runner.SetAutostart(true)
		err = a.runner.Restart()
	default:
		errJSON(w, http.StatusNotFound, T("unbekannte Aktion", "unknown action"))
		return
	}
	a.mon.Poke()
	if err != nil {
		errJSON(w, http.StatusOK, AsMsg(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": a.runner.Status()})
}

func (a *App) handleLogs(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 || n > 2000 {
		n = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": a.runner.Logs(n)})
}

// ---------------------------------------------------------------- Hilfsfunktionen

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// writeFileAtomic schreibt über eine eindeutige Temp-Datei im selben Verzeichnis,
// damit gleichzeitige Schreiber sich nicht gegenseitig die Temp-Datei überschreiben.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, perm)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
