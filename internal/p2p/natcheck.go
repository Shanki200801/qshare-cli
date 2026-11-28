package p2p

import (
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/pion/stun/v4"
)

// NATReport is the result of asking several STUN servers, from ONE local UDP
// socket, which public address they see us at.
type NATReport struct {
	Local  string
	Mapped map[string]string // STUN server -> public ip:port it saw
	Errors map[string]error
}

// Verdict interprets the report:
//   - same public ip:port from every server -> "endpoint-independent" NAT
//     (cone NAT): the port STUN tells us is the one our peer can use, so hole
//     punching usually works.
//   - different ports per server -> "endpoint-dependent" (symmetric) NAT: the
//     port is chosen per destination, so the one we learned from STUN is
//     useless to the peer, and hole punching usually fails.
func (r NATReport) Verdict() string {
	seen := map[string]bool{}
	for _, m := range r.Mapped {
		seen[m] = true
	}
	switch {
	case len(r.Mapped) == 0:
		return "no STUN replies: outbound UDP looks blocked, so only the relay will work"
	case len(r.Mapped) == 1:
		return "only one STUN server answered; can't tell the NAT type"
	case len(seen) == 1:
		return "endpoint-independent mapping (cone NAT): direct connections should usually work"
	default:
		return "endpoint-dependent mapping (symmetric NAT): direct connections will usually fail and use the relay"
	}
}

// CheckNAT sends a STUN binding request to each server from the same socket.
func CheckNAT(servers []string, timeout time.Duration) (NATReport, error) {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return NATReport{}, err
	}
	defer conn.Close()
	rep := NATReport{Local: conn.LocalAddr().String(), Mapped: map[string]string{}, Errors: map[string]error{}}
	for _, s := range servers {
		host := strings.TrimPrefix(strings.TrimPrefix(s, "stun:"), "stun://")
		mapped, err := query(conn, host, timeout)
		if err != nil {
			rep.Errors[host] = err
			continue
		}
		rep.Mapped[host] = mapped
	}
	return rep, nil
}

func query(conn *net.UDPConn, host string, timeout time.Duration) (string, error) {
	raddr, err := net.ResolveUDPAddr("udp4", host)
	if err != nil {
		return "", err
	}
	req := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	buf := make([]byte, 1500)
	for attempt := 0; attempt < 3; attempt++ { // UDP: retry on loss
		if _, err := conn.WriteToUDP(req.Raw, raddr); err != nil {
			return "", err
		}
		conn.SetReadDeadline(time.Now().Add(timeout / 3))
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				break // timeout: resend
			}
			if !from.IP.Equal(raddr.IP) {
				continue
			}
			res := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
			if err := res.Decode(); err != nil || res.TransactionID != req.TransactionID {
				continue
			}
			var xor stun.XORMappedAddress
			if err := xor.GetFrom(res); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s:%d", xor.IP, xor.Port), nil
		}
	}
	return "", fmt.Errorf("no reply")
}
