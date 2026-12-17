// Subnetz-Routing ins NAS-Netz (Ergänzung, nicht Teil von nebula/service).
//
// Enthält das Zertifikat des Knotens „unsafe networks“ (nebula-cert -unsafe-networks bzw. -subnets),
// leitet Nebula Pakete an diese Netze an den Userspace-Stack weiter. Ohne Kernel-Routing beendet der
// Stack solche TCP- und UDP-Verbindungen selbst und baut sie vom NAS aus über normale Sockets zum
// eigentlichen Ziel neu auf. Welche Pakete überhaupt ankommen, entscheiden Zertifikat und
// Nebula-Firewall (local_cidr); hier wird zusätzlich nur in die Netze des Zertifikats verbunden.

package nebsvc

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	routeDialTimeout = 10 * time.Second
	udpIdleTimeout   = 2 * time.Minute
)

// RoutedNetworks liefert die Netze, in die dieser Knoten Verbindungen weiterleitet.
func (s *Service) RoutedNetworks() []netip.Prefix {
	return append([]netip.Prefix(nil), s.routes...)
}

// routedTarget prüft, ob addr in einem weitergeleiteten Netz liegt und keine eigene Nebula-Adresse ist.
func (s *Service) routedTarget(addr tcpip.Address) (netip.Addr, bool) {
	a, ok := netip.AddrFromSlice(addr.AsSlice())
	if !ok || len(s.routes) == 0 {
		return netip.Addr{}, false
	}
	a = a.Unmap()
	if _, own := s.own[a]; own {
		return netip.Addr{}, false
	}
	for _, p := range s.routes {
		if p.Contains(a) {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// proxyTCP baut die Verbindung zum Ziel im NAS-Netz auf und nimmt erst danach die Verbindung
// aus dem Tunnel an. So bekommt der Absender ein RST, wenn das Ziel nicht erreichbar ist.
func (s *Service) proxyTCP(r *tcp.ForwarderRequest, dst netip.Addr) {
	id := r.ID()
	out, err := net.DialTimeout("tcp", net.JoinHostPort(dst.String(), strconv.Itoa(int(id.LocalPort))), routeDialTimeout)
	if err != nil {
		r.Complete(true)
		return
	}
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		_ = out.Close()
		r.Complete(true)
		return
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	in := gonet.NewTCPConn(&wq, ep)
	pipeTCP(in, out)
}

type closeWriter interface{ CloseWrite() error }

// pipeTCP kopiert in beide Richtungen und reicht ein halbseitiges Schließen weiter.
func pipeTCP(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	_ = a.Close()
	_ = b.Close()
}

// udpHandler leitet UDP-Datenströme ins NAS-Netz weiter. Pakete an andere Adressen
// (z. B. die eigene Nebula-IP) bleiben unbehandelt und werden wie bisher abgewiesen.
func (s *Service) udpHandler(r *udp.ForwarderRequest) bool {
	id := r.ID()
	dst, ok := s.routedTarget(id.LocalAddress)
	if !ok {
		return false
	}
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		return false
	}
	in := gonet.NewUDPConn(&wq, ep)
	out, err := net.Dial("udp", net.JoinHostPort(dst.String(), strconv.Itoa(int(id.LocalPort))))
	if err != nil {
		_ = in.Close()
		return true
	}
	go pipeUDP(in, out)
	return true
}

// pipeUDP kopiert Datagramme in beide Richtungen, bis eine Seite udpIdleTimeout lang still ist.
func pipeUDP(a, b net.Conn) {
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}
	var mu sync.Mutex
	last := time.Now()
	touch := func() {
		mu.Lock()
		last = time.Now()
		mu.Unlock()
	}
	idle := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return time.Since(last) >= udpIdleTimeout
	}
	cp := func(dst, src net.Conn) {
		defer stop()
		buf := make([]byte, 65535)
		for {
			_ = src.SetReadDeadline(time.Now().Add(udpIdleTimeout))
			n, err := src.Read(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() && !idle() {
					continue // die andere Richtung ist noch aktiv
				}
				return
			}
			touch()
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}
	go cp(a, b)
	cp(b, a)
}
