package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nebula-webui/nebsvc"
)

// Forward leitet einen TCP-Port der Nebula-IP an einen Dienst auf dem NAS weiter.
type Forward struct {
	Name    string `json:"name"`
	Port    int    `json:"port"`    // Port auf der Nebula-IP
	Target  string `json:"target"`  // Ziel auf dem NAS, z. B. 127.0.0.1:5001
	Enabled bool   `json:"enabled"` // aktiv?
}

type ForwardState struct {
	Forward
	Active      bool   `json:"active"`
	Error       string `json:"error,omitempty"`
	Connections int64  `json:"connections"` // gerade offen
	Total       int64  `json:"total"`       // seit Start
}

var defaultForwards = []Forward{
	{Name: "DSM (HTTP)", Port: 5000, Target: "127.0.0.1:5000", Enabled: true},
	{Name: "DSM (HTTPS)", Port: 5001, Target: "127.0.0.1:5001", Enabled: true},
	{Name: "SMB", Port: 445, Target: "127.0.0.1:445", Enabled: true},
	{Name: "SSH", Port: 22, Target: "127.0.0.1:22", Enabled: false},
}

type fwdEntry struct {
	rule  Forward
	ln    net.Listener
	err   string
	open  atomic.Int64
	total atomic.Int64
}

type Forwarder struct {
	app *App

	mu      sync.Mutex
	rules   []Forward
	svc     *nebsvc.Service
	entries map[int]*fwdEntry
}

func NewForwarder(a *App) *Forwarder {
	f := &Forwarder{app: a, entries: map[int]*fwdEntry{}}
	f.rules = f.load()
	return f
}

func (f *Forwarder) path() string { return filepath.Join(f.app.VarDir, "forwards.json") }

func (f *Forwarder) load() []Forward {
	var rules []Forward
	b, err := os.ReadFile(f.path())
	if err != nil || json.Unmarshal(b, &rules) != nil {
		return append([]Forward(nil), defaultForwards...)
	}
	return rules
}

func validateForwards(rules []Forward) ([]Forward, error) {
	seen := map[int]bool{}
	out := make([]Forward, 0, len(rules))
	for i, r := range rules {
		r.Name = strings.TrimSpace(r.Name)
		r.Target = strings.TrimSpace(r.Target)
		if r.Port < 1 || r.Port > 65535 {
			return nil, Tf("Zeile %d: Port %d ungültig", "Row %d: invalid port %d", i+1, r.Port)
		}
		if seen[r.Port] {
			return nil, Tf("Port %d ist doppelt vergeben", "Port %d is used twice", r.Port)
		}
		seen[r.Port] = true
		if !strings.Contains(r.Target, ":") {
			r.Target = "127.0.0.1:" + r.Target
		}
		host, port, err := net.SplitHostPort(r.Target)
		if err != nil || host == "" {
			return nil, Tf("Zeile %d: Ziel %q ungültig (erwartet Host:Port)", "Row %d: invalid target %q (expected host:port)", i+1, r.Target)
		}
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return nil, Tf("Zeile %d: Ziel-Port %q ungültig", "Row %d: invalid target port %q", i+1, port)
		}
		if r.Name == "" {
			r.Name = "Port " + strconv.Itoa(r.Port)
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out, nil
}

// SetRules speichert neue Regeln und wendet sie sofort an (ohne Nebula-Neustart).
func (f *Forwarder) SetRules(rules []Forward) error {
	rules, err := validateForwards(rules)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(rules, "", "  ")
	f.mu.Lock() // Speichern und Anwenden unter einer Sperre, damit Datei und aktive Regeln übereinstimmen
	defer f.mu.Unlock()
	if err := writeFileAtomic(f.path(), b, 0o600); err != nil {
		return err
	}
	f.rules = rules
	f.closeAllLocked()
	f.openAllLocked()
	return nil
}

func (f *Forwarder) Attach(svc *nebsvc.Service) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeAllLocked()
	f.svc = svc
	f.openAllLocked()
}

// Detach schließt die Weiterleitungen, aber nur, wenn sie noch zu svc gehören.
// So kann ein verspätetes Detach eines alten Dienstes nicht die Weiterleitungen
// eines inzwischen neu gestarteten Nebula schließen.
func (f *Forwarder) Detach(svc *nebsvc.Service) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.svc != svc {
		return
	}
	f.closeAllLocked()
	f.svc = nil
}

func (f *Forwarder) closeAllLocked() {
	for _, e := range f.entries {
		if e.ln != nil {
			_ = e.ln.Close()
		}
	}
	f.entries = map[int]*fwdEntry{}
}

func (f *Forwarder) openAllLocked() {
	for _, r := range f.rules {
		e := &fwdEntry{rule: r}
		f.entries[r.Port] = e
		if !r.Enabled || f.svc == nil {
			continue
		}
		ln, err := f.svc.Listen("tcp", ":"+strconv.Itoa(r.Port))
		if err != nil {
			e.err = err.Error()
			continue
		}
		e.ln = ln
		go f.serve(e)
	}
}

func (f *Forwarder) serve(e *fwdEntry) {
	for {
		c, err := e.ln.Accept()
		if err != nil {
			return
		}
		go f.pipe(e, c)
	}
}

func (f *Forwarder) pipe(e *fwdEntry, in net.Conn) {
	e.open.Add(1)
	e.total.Add(1)
	defer e.open.Add(-1)
	defer in.Close()

	out, err := net.DialTimeout("tcp", e.rule.Target, 5*time.Second)
	if err != nil {
		f.app.runner.appendLog(fmt.Sprintf("[webui] Weiterleitung %d → %s: %v", e.rule.Port, e.rule.Target, err))
		return
	}
	defer out.Close()

	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
		done <- struct{}{}
	}
	go cp(out, in)
	go cp(in, out)
	<-done
	<-done
}

func (f *Forwarder) States() []ForwardState {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ForwardState, 0, len(f.rules))
	for _, r := range f.rules {
		st := ForwardState{Forward: r}
		if e := f.entries[r.Port]; e != nil {
			st.Active = e.ln != nil
			st.Error = e.err
			st.Connections = e.open.Load()
			st.Total = e.total.Load()
		}
		out = append(out, st)
	}
	return out
}
