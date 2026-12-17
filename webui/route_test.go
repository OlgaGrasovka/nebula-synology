package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/cert"
	"github.com/slackhq/nebula/cert_test"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/logging"
	"github.com/slackhq/nebula/overlay"
	"github.com/slackhq/nebula/routing"

	"nebula-webui/nebsvc"
)

// routedDevice ist ein Userspace-Gerät mit einer festen unsafe_route, wie sie ein
// normaler Client mit TUN-Gerät aus tun.unsafe_routes hätte.
type routedDevice struct {
	*overlay.UserDevice
	route   netip.Prefix
	gateway netip.Addr
}

func (d *routedDevice) RoutesFor(ip netip.Addr) routing.Gateways {
	if d.route.Contains(ip) {
		return routing.Gateways{routing.NewGateway(d.gateway, 1)}
	}
	return d.UserDevice.RoutesFor(ip)
}

// lanIPv4 sucht eine eigene, nicht-lokale IPv4-Adresse als Stellvertreter für ein Gerät im NAS-Netz.
func lanIPv4(t *testing.T) netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				ip = ip.Unmap()
				if ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
					// nur Adressen, an die sich wirklich binden lässt (Adapter kann inaktiv sein)
					if l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0")); err == nil {
						l.Close()
						return ip
					}
				}
			}
		}
	}
	t.Skip("keine IPv4-Adresse außer localhost gefunden")
	return netip.Addr{}
}

func startSvc(t *testing.T, cfg string, dev overlay.DeviceFactory) *nebsvc.Service {
	t.Helper()
	c := config.NewC(discardLog)
	if err := c.LoadString(cfg); err != nil {
		t.Fatal(err)
	}
	ctrl, err := nebula.Main(c, false, "test", logging.NewLogger(io.Discard), dev)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := nebsvc.New(ctrl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(); _ = svc.Wait() })
	return svc
}

// TestSubnetRouting: Ein Client erreicht über das NAS (Zertifikat mit unsafe network)
// einen TCP- und einen UDP-Dienst im „NAS-Netz“.
func TestSubnetRouting(t *testing.T) {
	lan := lanIPv4(t)
	route := netip.PrefixFrom(lan, 32)

	// Dienste im NAS-Netz
	tl, err := net.Listen("tcp", net.JoinHostPort(lan.String(), "0"))
	if err != nil {
		t.Skip(err)
	}
	defer tl.Close()
	go func() {
		for {
			conn, err := tl.Accept()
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
	ul, err := net.ListenPacket("udp", net.JoinHostPort(lan.String(), "0"))
	if err != nil {
		t.Skip(err)
	}
	defer ul.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := ul.ReadFrom(buf)
			if err != nil {
				return
			}
			ul.WriteTo(append([]byte("udp:"), buf[:n]...), from)
		}
	}()

	ca, _, caKey, caPEM := cert_test.NewTestCaCert(cert.Version2, cert.Curve_CURVE25519, time.Now(), time.Now().Add(time.Hour), nil, []netip.Prefix{route}, nil)
	mk := func(name, ip string, unsafe []netip.Prefix) string {
		_, _, key, crt := cert_test.NewTestCert(cert.Version2, cert.Curve_CURVE25519, ca, caKey, name, time.Now(), time.Now().Add(time.Hour),
			[]netip.Prefix{netip.MustParsePrefix(ip + "/24")}, unsafe, []string{"test"})
		return pkiYAML(caPEM, crt, key)
	}

	// NAS: Lighthouse und Gateway ins NAS-Netz. Für das NAS-Netz braucht die Regel local_cidr.
	nasPort := freeUDPPort(t)
	nas := startSvc(t, mk("synology", "10.43.0.10", []netip.Prefix{route})+fmt.Sprintf(`
firewall:
  outbound:
    - port: any
      proto: any
      host: any
  inbound:
    - port: any
      proto: any
      host: any
    - port: any
      proto: any
      host: any
      local_cidr: %s
lighthouse:
  am_lighthouse: true
listen:
  host: 127.0.0.1
  port: %d
`, route, nasPort), overlay.NewUserDeviceFromConfig)

	if got := nas.RoutedNetworks(); len(got) != 1 || got[0] != route {
		t.Fatalf("RoutedNetworks = %v, erwartet [%s]", got, route)
	}

	// Client mit unsafe_route über das NAS
	gw := netip.MustParseAddr("10.43.0.10")
	client := startSvc(t, mk("laptop", "10.43.0.20", nil)+firewallAny+fmt.Sprintf(`
static_host_map:
  "10.43.0.10": ["127.0.0.1:%d"]
lighthouse:
  am_lighthouse: false
  interval: 1
  hosts:
    - "10.43.0.10"
listen:
  host: 127.0.0.1
  port: 0
handshakes:
  try_interval: 200ms
`, nasPort), func(c *config.C, l *slog.Logger, nets []netip.Prefix, routines int) (overlay.Device, error) {
		d, err := overlay.NewUserDevice(nets)
		if err != nil {
			return nil, err
		}
		return &routedDevice{UserDevice: d.(*overlay.UserDevice), route: route, gateway: gw}, nil
	})

	// TCP ins NAS-Netz (erste Versuche dürfen am Handshake scheitern)
	target := tl.Addr().String()
	var reply string
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		conn, err := client.DialContext(ctx, "tcp", target)
		cancel()
		if err != nil {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		conn.Write([]byte("hallo\n"))
		reply, _ = bufio.NewReader(conn).ReadString('\n')
		conn.Close()
		if reply != "" {
			break
		}
	}
	if reply != "echo:hallo\n" {
		t.Fatalf("TCP über Subnetz-Routing lieferte %q", reply)
	}

	// UDP ins NAS-Netz
	uc, err := client.Dial("udp", ul.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	var got string
	buf := make([]byte, 1500)
	for i := 0; i < 10 && got == ""; i++ {
		uc.Write([]byte("ping"))
		uc.SetReadDeadline(time.Now().Add(time.Second))
		if n, err := uc.Read(buf); err == nil {
			got = string(buf[:n])
		}
	}
	if got != "udp:ping" {
		t.Fatalf("UDP über Subnetz-Routing lieferte %q", got)
	}

	// Ping ins NAS-Netz wird nicht beantwortet (kein ICMP ohne root); das NAS antwortet auch nicht stellvertretend.

	// Geschlossener Port im NAS-Netz: Verbindung wird abgewiesen statt zu hängen.
	closed, _ := net.Listen("tcp", net.JoinHostPort(lan.String(), "0"))
	closedAddr := closed.Addr().String()
	closed.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if conn, err := client.DialContext(ctx, "tcp", closedAddr); err == nil {
		conn.Close()
		t.Fatal("Verbindung zu geschlossenem Port wurde angenommen")
	} else if ctx.Err() != nil || !strings.Contains(strings.ToLower(err.Error()), "refused") {
		t.Fatalf("erwartet „connection refused“, bekommen: %v", err)
	}
}
