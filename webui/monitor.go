package main

import (
	"context"
	"errors"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/cert"

	"nebula-webui/nebsvc"
)

// Monitor liest periodisch Hostmap und eigenes Zertifikat direkt aus Nebula und pingt die Lighthouses.
type Monitor struct {
	app  *App
	mu   sync.Mutex
	snap Snapshot
	poke chan struct{}
}

type Snapshot struct {
	Self        *SelfInfo         `json:"self"`
	Hosts       []HostEntry       `json:"hosts"`
	Lighthouses []LighthouseEntry `json:"lighthouses"`
	UpdatedAt   time.Time         `json:"updatedAt"`
}

type SelfInfo struct {
	Name     string   `json:"name"`
	IPs      []string `json:"ips"`
	Groups   []string `json:"groups"`
	NotAfter string   `json:"notAfter"`
	Routes   []string `json:"routes"` // Netze ins NAS-Netz (unsafe networks des Zertifikats)
}

type HostEntry struct {
	VpnIP       string   `json:"vpnIp"`
	Name        string   `json:"name"`
	Mode        string   `json:"mode"` // direct | relay | pending
	Remote      string   `json:"remote"`
	Relays      []string `json:"relays"`
	RemoteAddrs []string `json:"remoteAddrs"`
	Groups      []string `json:"groups"`
	Lighthouse  bool     `json:"lighthouse"`
}

type PingResult struct {
	Sent  int       `json:"sent"`
	Recv  int       `json:"recv"`
	AvgMs float64   `json:"avgMs"`
	MinMs float64   `json:"minMs"`
	MaxMs float64   `json:"maxMs"`
	Error *Msg      `json:"error,omitempty"`
	At    time.Time `json:"at"`
}

type LighthouseEntry struct {
	VpnIP    string      `json:"vpnIp"`
	Name     string      `json:"name"`
	Underlay []string    `json:"underlay"`
	Tunnel   string      `json:"tunnel"` // direct | relay | pending | none
	Remote   string      `json:"remote"`
	Ping     *PingResult `json:"ping"`
}

func NewMonitor(a *App) *Monitor {
	return &Monitor{app: a, poke: make(chan struct{}, 1)}
}

func (m *Monitor) Poke() {
	select {
	case m.poke <- struct{}{}:
	default:
	}
}

func (m *Monitor) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.snap
	if s.Hosts == nil {
		s.Hosts = []HostEntry{}
	}
	if s.Lighthouses == nil {
		s.Lighthouses = []LighthouseEntry{}
	}
	return s
}

func (m *Monitor) Run() {
	pings := map[string]*PingResult{}
	var lastPing time.Time
	var lastSvc *nebsvc.Service
	for {
		svc := m.app.runner.Service()
		cfg := m.app.readConfigInfo()
		if svc != lastSvc {
			pings = map[string]*PingResult{}
			lastPing = time.Time{}
			lastSvc = svc
		}

		var hosts []HostEntry
		var self *SelfInfo
		if svc != nil {
			hosts = collectHosts(svc.Control(), cfg)
			self = collectSelf(svc.Control())
			if time.Since(lastPing) >= 10*time.Second {
				pings = pingAll(svc, cfg.Lighthouses)
				lastPing = time.Now()
			}
		}

		lhs := make([]LighthouseEntry, 0, len(cfg.Lighthouses))
		for _, ip := range cfg.Lighthouses {
			e := LighthouseEntry{VpnIP: ip, Underlay: cfg.StaticHostMap[ip], Tunnel: "none", Ping: pings[ip]}
			if e.Underlay == nil {
				e.Underlay = []string{}
			}
			for _, h := range hosts {
				if h.VpnIP == ip {
					e.Tunnel, e.Remote, e.Name = h.Mode, h.Remote, h.Name
				}
			}
			lhs = append(lhs, e)
		}

		m.mu.Lock()
		m.snap = Snapshot{Self: self, Hosts: hosts, Lighthouses: lhs, UpdatedAt: time.Now()}
		m.mu.Unlock()

		select {
		case <-time.After(3 * time.Second):
		case <-m.poke:
			time.Sleep(1500 * time.Millisecond)
			lastPing = time.Time{}
		}
	}
}

func certInfo(c cert.Certificate) (name string, groups []string) {
	if c == nil {
		return "", []string{}
	}
	g := c.Groups()
	if g == nil {
		g = []string{}
	}
	return c.Name(), g
}

func collectHosts(ctrl *nebula.Control, cfg ConfigInfo) []HostEntry {
	lh := map[string]bool{}
	for _, ip := range cfg.Lighthouses {
		lh[ip] = true
	}
	seen := map[string]bool{}
	var hosts []HostEntry
	add := func(hi nebula.ControlHostInfo, pending bool) {
		if len(hi.VpnAddrs) == 0 {
			return
		}
		ip := hi.VpnAddrs[0].String()
		if seen[ip] {
			return
		}
		seen[ip] = true
		h := HostEntry{VpnIP: ip, Relays: []string{}, RemoteAddrs: []string{}}
		h.Name, h.Groups = certInfo(hi.Cert)
		if hi.CurrentRemote.IsValid() {
			h.Remote = hi.CurrentRemote.String()
		}
		for _, a := range hi.RemoteAddrs {
			h.RemoteAddrs = append(h.RemoteAddrs, a.String())
		}
		for _, a := range hi.CurrentRelaysToMe {
			h.Relays = append(h.Relays, a.String())
		}
		switch {
		case pending:
			h.Mode = "pending"
		case h.Remote != "":
			h.Mode = "direct"
		case len(h.Relays) > 0:
			h.Mode = "relay"
		default:
			h.Mode = "pending"
		}
		h.Lighthouse = lh[ip]
		hosts = append(hosts, h)
	}
	for _, hi := range ctrl.ListHostmapHosts(false) {
		add(hi, false)
	}
	// Die Liste der laufenden Handshakes (ListHostmapHosts(true)) wird bewusst nicht abgefragt:
	// In Nebula 1.12.0 sortiert sie die Adressliste ohne Sperre, während der Handshake sie liest
	// (Data Race, vom Race-Detector in CI gefunden).
	sort.Slice(hosts, func(i, j int) bool { return ipLess(hosts[i].VpnIP, hosts[j].VpnIP) })
	if hosts == nil {
		hosts = []HostEntry{}
	}
	return hosts
}

func collectSelf(ctrl *nebula.Control) *SelfInfo {
	nets := ctrl.Device().Networks()
	if len(nets) == 0 {
		return nil
	}
	si := &SelfInfo{IPs: []string{}, Routes: []string{}}
	for _, n := range nets {
		si.IPs = append(si.IPs, n.String())
	}
	if c := ctrl.GetCertByVpnIp(nets[0].Addr()); c != nil {
		si.Name, si.Groups = certInfo(c)
		si.NotAfter = c.NotAfter().Format(time.RFC3339)
		for _, n := range c.UnsafeNetworks() {
			si.Routes = append(si.Routes, n.String())
		}
	}
	return si
}

func pingAll(svc *nebsvc.Service, ips []string) map[string]*PingResult {
	res := map[string]*PingResult{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ip := range ips {
		ip := ip
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := pingHost(svc, ip, 3)
			mu.Lock()
			res[ip] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res
}

var pingSeq atomic.Uint32

func nextSeq() uint16 {
	return uint16(pingSeq.Add(1))
}

func pingHost(svc *nebsvc.Service, ip string, count int) *PingResult {
	r := &PingResult{At: time.Now()}
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		r.Error = optMsg(T("ungültige IP", "invalid IP"))
		return r
	}
	var sum float64
	var lastErr error
	for i := 0; i < count; i++ {
		r.Sent++
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		d, err := svc.Ping(ctx, addr, nextSeq())
		cancel()
		if err != nil {
			lastErr = err
		} else {
			ms := float64(d.Microseconds()) / 1000
			if r.Recv == 0 || ms < r.MinMs {
				r.MinMs = ms
			}
			if ms > r.MaxMs {
				r.MaxMs = ms
			}
			sum += ms
			r.Recv++
		}
		if i < count-1 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if r.Recv > 0 {
		r.AvgMs = sum / float64(r.Recv)
	} else if errors.Is(lastErr, nebsvc.ErrPingTimeout) {
		r.Error = optMsg(T("Zeitüberschreitung", "timeout"))
	} else if lastErr != nil {
		r.Error = optMsg(AsMsg(lastErr))
	}
	return r
}

func ipLess(a, b string) bool {
	ia, ea := netip.ParseAddr(a)
	ib, eb := netip.ParseAddr(b)
	if ea != nil || eb != nil {
		return a < b
	}
	return ia.Less(ib)
}
