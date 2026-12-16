package nebsvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/slackhq/nebula"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// Control gibt Zugriff auf Nebulas Steuerung (Hostmap, Zertifikate).
func (s *Service) Control() *nebula.Control { return s.control }

// ErrPingTimeout meldet, dass keine Antwort kam.
var ErrPingTimeout = errors.New("ping timeout")

// Ping sendet ein ICMP-Echo über den Nebula-Tunnel und misst die Antwortzeit.
// Es läuft komplett im Userspace-Stack, braucht also kein TUN-Gerät.
func (s *Service) Ping(ctx context.Context, dst netip.Addr, seq uint16) (time.Duration, error) {
	var (
		transport tcpip.TransportProtocolNumber
		network   tcpip.NetworkProtocolNumber
		addr      tcpip.Address
		pkt       []byte
	)
	payload := []byte("nebula-webui-ping")
	if dst.Is4() || dst.Is4In6() {
		dst = dst.Unmap()
		transport, network, addr = icmp.ProtocolNumber4, ipv4.ProtocolNumber, tcpip.AddrFrom4(dst.As4())
		h := header.ICMPv4(make([]byte, header.ICMPv4MinimumSize+len(payload)))
		h.SetType(header.ICMPv4Echo)
		h.SetSequence(seq)
		copy(h.Payload(), payload)
		pkt = h
	} else {
		transport, network, addr = icmp.ProtocolNumber6, ipv6.ProtocolNumber, tcpip.AddrFrom16(dst.As16())
		h := header.ICMPv6(make([]byte, header.ICMPv6EchoMinimumSize+len(payload)))
		h.SetType(header.ICMPv6EchoRequest)
		h.SetSequence(seq)
		copy(h[header.ICMPv6EchoMinimumSize:], payload)
		pkt = h
	}

	var wq waiter.Queue
	ep, terr := s.ipstack.NewEndpoint(transport, network, &wq)
	if terr != nil {
		return 0, fmt.Errorf("ICMP-Endpunkt: %s", terr)
	}
	defer ep.Close()

	we, ch := waiter.NewChannelEntry(waiter.ReadableEvents)
	wq.EventRegister(&we)
	defer wq.EventUnregister(&we)

	var r bytes.Reader
	r.Reset(pkt)
	start := time.Now()
	if _, terr := ep.Write(&r, tcpip.WriteOptions{To: &tcpip.FullAddress{NIC: nicID, Addr: addr}}); terr != nil {
		return 0, fmt.Errorf("senden: %s", terr)
	}

	for {
		var buf bytes.Buffer
		_, terr := ep.Read(&buf, tcpip.ReadOptions{})
		if terr != nil {
			if _, ok := terr.(*tcpip.ErrWouldBlock); ok {
				select {
				case <-ch:
					continue
				case <-ctx.Done():
					return 0, ErrPingTimeout
				}
			}
			return 0, fmt.Errorf("empfangen: %s", terr)
		}
		b := buf.Bytes()
		if network == ipv4.ProtocolNumber {
			h := header.ICMPv4(b)
			if len(b) >= header.ICMPv4MinimumSize && h.Type() == header.ICMPv4EchoReply && h.Sequence() == seq {
				return time.Since(start), nil
			}
		} else {
			h := header.ICMPv6(b)
			if len(b) >= header.ICMPv6EchoMinimumSize && h.Type() == header.ICMPv6EchoReply && h.Sequence() == seq {
				return time.Since(start), nil
			}
		}
	}
}
