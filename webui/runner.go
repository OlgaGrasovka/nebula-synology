package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/logging"
	"github.com/slackhq/nebula/overlay"

	"nebula-webui/nebsvc"
)

// Runner betreibt Nebula im selben Prozess mit Userspace-Netzwerk-Stack (kein TUN-Gerät nötig)
// und startet es bei unerwartetem Ende neu.
type Runner struct {
	app *App

	mu         sync.Mutex
	svc        *nebsvc.Service
	want       bool
	startedAt  time.Time
	lastExit   Msg
	lastExitAt time.Time
	restarts   int
	backoff    time.Duration
	gen        int
	autostart  bool

	logMu   sync.Mutex
	logs    []string
	logHead int
	logFull bool
	logFile *os.File
	logSize int64
	partial []byte
}

const logRingSize = 1000

func NewRunner(a *App) *Runner {
	r := &Runner{app: a, logs: make([]string, logRingSize), backoff: 2 * time.Second, autostart: true}
	r.loadState()
	return r
}

// ---------------------------------------------------------------- Autostart-Zustand

func (r *Runner) statePath() string { return filepath.Join(r.app.VarDir, "state.json") }

func (r *Runner) loadState() {
	b, err := os.ReadFile(r.statePath())
	if err != nil {
		return
	}
	var st struct {
		Autostart *bool `json:"autostart"`
	}
	if json.Unmarshal(b, &st) == nil && st.Autostart != nil {
		r.autostart = *st.Autostart
	}
}

func (r *Runner) Autostart() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.autostart
}

func (r *Runner) SetAutostart(v bool) {
	r.mu.Lock()
	r.autostart = v
	r.mu.Unlock()
	b, _ := json.Marshal(map[string]bool{"autostart": v})
	_ = writeFileAtomic(r.statePath(), b, 0o600)
}

// ---------------------------------------------------------------- Start / Stopp

func (r *Runner) Start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.want = true
	r.backoff = 2 * time.Second
	return r.startLocked()
}

func (r *Runner) startLocked() (err error) {
	if r.svc != nil {
		return nil
	}
	if !fileExists(r.app.UserCfg) {
		return T("keine Konfiguration installiert", "no configuration installed")
	}
	r.gen++
	gen := r.gen

	defer func() {
		if p := recover(); p != nil {
			err = Tf("Nebula-Absturz beim Start: %v", "Nebula crashed during start: %v", p)
		}
		if err != nil {
			r.setExitLocked(AsMsg(err))
			r.scheduleRestartLocked(gen)
		}
	}()

	l := logging.NewLogger(r)
	c := config.NewC(l)
	if err := c.Load(r.app.UserCfg); err != nil {
		return Wrap(T("Konfiguration nicht ladbar: ", "cannot load configuration: "), err)
	}
	if err := logging.ApplyConfig(l, c); err != nil {
		r.appendLog("[webui] Logging-Einstellungen ignoriert: " + err.Error())
	}
	ctrl, err := nebula.Main(c, false, r.app.NebulaVersion(), l, overlay.NewUserDeviceFromConfig)
	if err != nil {
		return Wrap(T("Nebula-Start fehlgeschlagen: ", "Nebula failed to start: "), err)
	}
	svc, err := nebsvc.New(ctrl)
	if err != nil {
		return Wrap(T("Netzwerk-Stack fehlgeschlagen: ", "network stack failed: "), err)
	}
	r.svc = svc
	r.startedAt = time.Now()
	r.appendLog("[webui] Nebula gestartet (Userspace-Modus)")
	r.app.fwd.Attach(svc)
	go r.wait(svc, gen)
	return nil
}

func (r *Runner) wait(svc *nebsvc.Service, gen int) {
	err := svc.Wait()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.svc == svc {
		r.svc = nil
	}
	r.app.fwd.Detach(svc)
	msg := T("Nebula beendet", "Nebula exited")
	if err != nil {
		msg = Wrap(T("Nebula beendet mit Fehler: ", "Nebula exited with error: "), err)
	}
	r.setExitLocked(msg)
	if time.Since(r.startedAt) > 30*time.Second {
		r.backoff = 2 * time.Second
	}
	r.scheduleRestartLocked(gen)
}

// scheduleRestartLocked plant einen Neustart, wenn Nebula laufen soll, aber nicht läuft.
func (r *Runner) scheduleRestartLocked(gen int) {
	if !r.want || r.gen != gen {
		return
	}
	delay := r.backoff
	r.backoff *= 2
	if r.backoff > 60*time.Second {
		r.backoff = 60 * time.Second
	}
	r.appendLog(fmt.Sprintf("[webui] Neustart in %s", delay))
	time.AfterFunc(delay, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.want && r.gen == gen && r.svc == nil {
			r.restarts++
			if err := r.startLocked(); err != nil {
				log.Printf("Neustart fehlgeschlagen: %v", err)
			}
		}
	})
}

// Stop beendet Nebula und wartet höchstens 15 s auf das Ende.
func (r *Runner) Stop() {
	r.mu.Lock()
	r.want = false
	r.gen++
	svc := r.svc
	r.svc = nil
	if svc != nil {
		r.app.fwd.Detach(svc) // noch unter r.mu, damit kein neuer Start dazwischenkommt
	}
	r.mu.Unlock()
	if svc == nil {
		return
	}
	r.appendLog("[webui] stoppe Nebula …")
	_ = svc.Close()
	done := make(chan struct{})
	go func() { _ = svc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		r.appendLog("[webui] Nebula reagiert nicht – fahre trotzdem fort")
	}
	r.mu.Lock()
	r.lastExit = T("gestoppt", "stopped")
	r.lastExitAt = time.Now()
	r.mu.Unlock()
}

// setExitLocked merkt sich, warum Nebula zuletzt geendet hat, und schreibt es ins Protokoll.
func (r *Runner) setExitLocked(m Msg) {
	r.lastExit = m
	r.lastExitAt = time.Now()
	r.appendLog("[webui] " + m.DE)
}

func (r *Runner) Restart() error {
	r.Stop()
	return r.Start()
}

func (r *Runner) Service() *nebsvc.Service {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.svc
}

// ---------------------------------------------------------------- Status

type ServiceStatus struct {
	State      string     `json:"state"` // running, stopped, noconfig, restarting
	Since      *time.Time `json:"since,omitempty"`
	UptimeSec  int64      `json:"uptimeSec,omitempty"`
	LastExit   *Msg       `json:"lastExit,omitempty"`
	LastExitAt *time.Time `json:"lastExitAt,omitempty"`
	Restarts   int        `json:"restarts"`
	Autostart  bool       `json:"autostart"`
}

func (r *Runner) Status() ServiceStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := ServiceStatus{Restarts: r.restarts, Autostart: r.autostart, LastExit: optMsg(r.lastExit)}
	if !r.lastExitAt.IsZero() {
		t := r.lastExitAt
		st.LastExitAt = &t
	}
	switch {
	case r.svc != nil:
		st.State = "running"
		t := r.startedAt
		st.Since = &t
		st.UptimeSec = int64(time.Since(r.startedAt).Seconds())
	case !fileExists(r.app.UserCfg):
		st.State = "noconfig"
	case r.want:
		st.State = "restarting"
	default:
		st.State = "stopped"
	}
	return st
}

// ---------------------------------------------------------------- Logs (io.Writer für Nebulas Logger)

func (r *Runner) Write(p []byte) (int, error) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	r.partial = append(r.partial, p...)
	for {
		i := bytes.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		r.appendLogLocked(string(r.partial[:i]))
		r.partial = r.partial[i+1:]
	}
	if len(r.partial) > 64<<10 {
		r.appendLogLocked(string(r.partial))
		r.partial = nil
	}
	return len(p), nil
}

func (r *Runner) appendLog(line string) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	r.appendLogLocked(time.Now().Format("2006-01-02 15:04:05") + " " + line)
}

func (r *Runner) appendLogLocked(line string) {
	r.logs[r.logHead] = line
	r.logHead = (r.logHead + 1) % len(r.logs)
	if r.logHead == 0 {
		r.logFull = true
	}
	path := filepath.Join(r.app.VarDir, "nebula.log")
	if r.logFile == nil {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		r.logFile = f
		if st, err := f.Stat(); err == nil {
			r.logSize = st.Size()
		}
	}
	n, _ := r.logFile.WriteString(line + "\n")
	r.logSize += int64(n)
	if r.logSize > 2<<20 {
		r.logFile.Close()
		r.logFile = nil
		_ = os.Rename(path, path+".1")
		r.logSize = 0
	}
}

func (r *Runner) Logs(n int) []string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	var all []string
	if r.logFull {
		all = append(all, r.logs[r.logHead:]...)
	}
	all = append(all, r.logs[:r.logHead]...)
	if len(all) > n {
		all = all[len(all)-n:]
	}
	out := make([]string, len(all))
	copy(out, all)
	return out
}
