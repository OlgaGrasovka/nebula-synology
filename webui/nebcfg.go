package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/logging"
	"github.com/slackhq/nebula/overlay"
)

// ConfigInfo ist das, was Oberfläche und Monitor aus der installierten config.yml brauchen.
type ConfigInfo struct {
	Present       bool                `json:"present"`
	ParseError    string              `json:"parseError,omitempty"`
	AmLighthouse  bool                `json:"amLighthouse"`
	Lighthouses   []string            `json:"-"` // nur für den Monitor
	StaticHostMap map[string][]string `json:"-"` // nur für den Monitor
}

var discardLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// readConfigInfo liest die installierte config.yml mit Nebulas eigenem Config-Parser.
func (a *App) readConfigInfo() ConfigInfo {
	info := ConfigInfo{StaticHostMap: map[string][]string{}, Lighthouses: []string{}}
	if !fileExists(a.UserCfg) {
		return info
	}
	info.Present = true

	c := config.NewC(discardLog)
	if err := c.Load(a.UserCfg); err != nil {
		info.ParseError = err.Error()
		return info
	}
	info.AmLighthouse = c.GetBool("lighthouse.am_lighthouse", false)
	info.Lighthouses = c.GetStringSlice("lighthouse.hosts", []string{})
	for k, v := range c.GetMap("static_host_map", map[string]any{}) {
		var addrs []string
		switch t := v.(type) {
		case []any:
			for _, x := range t {
				addrs = append(addrs, fmt.Sprint(x))
			}
		default:
			addrs = append(addrs, fmt.Sprint(t))
		}
		info.StaticHostMap[k] = addrs
	}
	return info
}

// prepareConfig normalisiert Zeilenenden und gibt Hinweise zu Einstellungen,
// die im Userspace-Modus keine Wirkung haben.
func prepareConfig(text string) (string, []Msg) {
	notes := []Msg{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimPrefix(text, string(rune(0xFEFF)))
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	c := config.NewC(discardLog)
	if err := c.LoadString(text); err == nil {
		if hasUnsafeRoutes(c) {
			notes = append(notes, T("tun.unsafe_routes hat auf dem NAS keine Wirkung. Für den Zugriff ins NAS-Netz gehört das Netz als unsafe network ins Zertifikat des NAS und unsafe_routes in die Config der anderen Geräte.",
				"tun.unsafe_routes has no effect on the NAS. To reach the NAS network, add the network to the NAS certificate as an unsafe network and put unsafe_routes into the config of the other devices."))
		}
		if c.GetBool("sshd.enabled", false) {
			if l := c.GetString("sshd.listen", ""); strings.HasSuffix(l, ":22") {
				notes = append(notes, T("sshd.listen auf Port 22 ist für den Paket-Benutzer nicht erlaubt – bitte einen Port über 1024 wählen.",
					"sshd.listen on port 22 is not allowed for the package user – please choose a port above 1024."))
			}
		}
		if p := c.GetInt("listen.port", 4242); p > 0 && p < 1024 {
			notes = append(notes, Tf("listen.port %d liegt unter 1024 und ist für den Paket-Benutzer nicht nutzbar.",
				"listen.port %d is below 1024 and cannot be used by the package user.", p))
		}
	}
	return text, notes
}

// hasUnsafeRoutes meldet, ob tun.unsafe_routes nicht leer ist.
func hasUnsafeRoutes(c *config.C) bool {
	r := c.Get("tun.unsafe_routes")
	return r != nil && len(fmt.Sprint(r)) > 2
}

// testConfig prüft eine Konfiguration wie „nebula -test“, aber im eigenen Prozess.
func (a *App) testConfig(cfg string) (ok bool, output Msg) {
	if strings.TrimSpace(cfg) == "" {
		return false, T("Die Konfiguration ist leer.", "The configuration is empty.")
	}
	defer func() {
		if p := recover(); p != nil {
			ok, output = false, Tf("Nebula-Fehler: %v", "Nebula error: %v", p)
		}
	}()
	c := config.NewC(discardLog)
	if err := c.LoadString(cfg); err != nil {
		return false, Wrap(T("YAML-Fehler: ", "YAML error: "), err)
	}
	var buf bytes.Buffer
	l := logging.NewLogger(&buf)
	if h, ok := l.Handler().(*logging.Handler); ok {
		h.SetLevel(slog.LevelWarn) // im Testmodus loggt Nebula sonst die komplette Config inkl. Schlüssel
	}
	_, err := nebula.Main(c, true, a.NebulaVersion(), l, overlay.NewUserDeviceFromConfig)
	out := strings.TrimSpace(buf.String())
	if err != nil {
		if out != "" {
			out += "\n"
		}
		return false, Plain(out + err.Error())
	}
	if out == "" {
		return true, T("Konfiguration ist gültig.", "Configuration is valid.")
	}
	return true, Plain(out)
}
