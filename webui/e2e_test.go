package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/cert"
	"github.com/slackhq/nebula/cert_test"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/logging"
	"github.com/slackhq/nebula/overlay"

	"nebula-webui/nebsvc"
)

const firewallAny = `
firewall:
  outbound:
    - port: any
      proto: any
      host: any
  inbound:
    - port: any
      proto: any
      host: any
`

func freeUDPPort(t *testing.T) int {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

func pkiYAML(caPEM, crtPEM, keyPEM []byte) string {
	return "pki:\n  ca: |\n" + indent(string(caPEM)) + "\n  cert: |\n" + indent(string(crtPEM)) + "\n  key: |\n" + indent(string(keyPEM)) + "\n"
}

// TestEndToEnd startet einen Lighthouse (10.42.0.1) und das „NAS“ (10.42.0.10) über die App
// und prüft Hostmap, Lighthouse-Ping und Port-Weiterleitung – alles ohne TUN/root.
func TestEndToEnd(t *testing.T) {
	ca, _, caKey, caPEM := cert_test.NewTestCaCert(cert.Version2, cert.Curve_CURVE25519, time.Now(), time.Now().Add(time.Hour), nil, nil, nil)
	mk := func(name, ip string) string {
		_, _, key, crt := cert_test.NewTestCert(cert.Version2, cert.Curve_CURVE25519, ca, caKey, name, time.Now(), time.Now().Add(time.Hour),
			[]netip.Prefix{netip.MustParsePrefix(ip + "/24")}, nil, []string{"test"})
		return pkiYAML(caPEM, crt, key)
	}

	// Lighthouse direkt über nebsvc
	lhPort := freeUDPPort(t)
	lhCfg := mk("lighthouse", "10.42.0.1") + firewallAny + fmt.Sprintf(`
lighthouse:
  am_lighthouse: true
listen:
  host: 127.0.0.1
  port: %d
`, lhPort)
	c := config.NewC(discardLog)
	if err := c.LoadString(lhCfg); err != nil {
		t.Fatal(err)
	}
	ctrl, err := nebula.Main(c, false, "test", logging.NewLogger(io.Discard), overlay.NewUserDeviceFromConfig)
	if err != nil {
		t.Fatal(err)
	}
	lh, err := nebsvc.New(ctrl)
	if err != nil {
		t.Fatal(err)
	}
	defer lh.Close()

	// Zieldienst auf dem „NAS“
	target, _ := net.Listen("tcp", "127.0.0.1:0")
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			go func() {
				line, _ := bufio.NewReader(conn).ReadString('\n')
				conn.Write([]byte("echo:" + line))
				conn.Close()
			}()
		}
	}()

	// App = NAS-Knoten
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	app := NewApp(dir)
	defer func() {
		app.runner.logMu.Lock()
		if app.runner.logFile != nil {
			app.runner.logFile.Close()
			app.runner.logFile = nil
		}
		app.runner.logMu.Unlock()
	}()
	nasCfg := mk("synology", "10.42.0.10") + firewallAny + fmt.Sprintf(`
static_host_map:
  "10.42.0.1": ["127.0.0.1:%d"]
lighthouse:
  am_lighthouse: false
  interval: 1
  hosts:
    - "10.42.0.1"
listen:
  host: 127.0.0.1
  port: 0
handshakes:
  try_interval: 200ms
`, lhPort)

	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	// Konfiguration prüfen und installieren über die API
	cfg, _ := prepareConfig(nasCfg)
	if ok, out := app.testConfig(cfg); !ok {
		t.Fatalf("config test: %s", out)
	}
	if ok, _ := app.testConfig("lighthouse: [kaputt"); ok {
		t.Fatal("kaputte config als gültig erkannt")
	}
	post := func(withHeader bool) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/config/install",
			strings.NewReader(fmt.Sprintf(`{"config": %q}`, nasCfg)))
		req.Header.Set("Content-Type", "application/json")
		if withHeader {
			req.Header.Set("X-Nebula-UI", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}
	// Ohne X-Nebula-UI-Header (z. B. Formular einer fremden Webseite) muss die Anfrage scheitern.
	if resp, b := post(false); resp.StatusCode != http.StatusForbidden || fileExists(app.UserCfg) {
		t.Fatalf("CSRF-Schutz greift nicht: %d %s", resp.StatusCode, b)
	}
	if _, b := post(true); !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("install: %s", b)
	}
	if err := app.fwd.SetRules([]Forward{{Name: "Echo", Port: 8080, Target: target.Addr().String(), Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	go app.mon.Run()
	defer app.runner.Stop()

	// Tunnel zum Lighthouse + Ping
	svc := app.runner.Service()
	if svc == nil {
		t.Fatal("Nebula läuft nicht")
	}
	var rtt time.Duration
	deadline := time.Now().Add(20 * time.Second)
	for {
		r := pingHost(svc, "10.42.0.1", 1)
		if r.Recv == 1 {
			rtt = time.Duration(r.AvgMs * float64(time.Millisecond))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("kein Ping zum Lighthouse: %s", r.Error)
		}
	}
	t.Logf("Lighthouse-Ping: %v", rtt)

	hosts := collectHosts(svc.Control(), app.readConfigInfo())
	if len(hosts) == 0 || hosts[0].VpnIP != "10.42.0.1" || hosts[0].Mode != "direct" || !hosts[0].Lighthouse || hosts[0].Name != "lighthouse" {
		t.Fatalf("hostmap: %+v", hosts)
	}
	self := collectSelf(svc.Control())
	if self == nil || self.Name != "synology" {
		t.Fatalf("self: %+v", self)
	}

	// Das NAS antwortet auf Ping an seine Nebula-IP
	if r := pingHost(lh, "10.42.0.10", 2); r.Recv == 0 {
		t.Fatalf("NAS antwortet nicht auf Ping: %s", r.Error)
	}

	// Port-Weiterleitung: Lighthouse verbindet sich zu 10.42.0.10:8080 → landet beim Zieldienst
	conn, err := lh.Dial("tcp", "10.42.0.10:8080")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	conn.Write([]byte("hallo\n"))
	got, _ := io.ReadAll(conn)
	conn.Close()
	if string(got) != "echo:hallo\n" {
		t.Fatalf("Weiterleitung lieferte %q", got)
	}

	// Optional: Oberfläche mit echten Daten offen halten (NEBULA_UI_ADDR=127.0.0.1:4243)
	if addr := os.Getenv("NEBULA_UI_ADDR"); addr != "" {
		_ = app.fwd.SetRules(append(defaultForwards, Forward{Name: "Echo-Test", Port: 8080, Target: target.Addr().String(), Enabled: true}))
		go http.ListenAndServe(addr, app.Handler())
		t.Logf("Oberfläche auf http://%s", addr)
		time.Sleep(8 * time.Minute)
	}

	// Status-API enthält alles
	time.Sleep(4 * time.Second)
	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	for _, want := range []string{`"state":"running"`, `"vpnIp":"10.42.0.1"`, `"mode":"direct"`, `"recv":`, `"active":true`, `"nebulaVersion":"1.12.0"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("Status ohne %s: %s", want, b)
		}
	}

	// Neustart und Stopp funktionieren
	if err := app.runner.Restart(); err != nil {
		t.Fatal(err)
	}
	app.runner.Stop()
	st := app.runner.Status()
	if st.State != "stopped" {
		t.Fatalf("Status nach Stop: %s", st.State)
	}
	// Meldungen kommen zweisprachig beim Browser an.
	if j, _ := json.Marshal(st); !strings.Contains(string(j), `"lastExit":{"de":"gestoppt","en":"stopped"}`) {
		t.Errorf("lastExit nicht zweisprachig: %s", j)
	}
	if _, err := os.Stat(filepath.Join(dir, "nebula.log")); err != nil {
		t.Fatal("kein Log geschrieben")
	}
}
