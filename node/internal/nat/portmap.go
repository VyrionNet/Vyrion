// Package nat makes a home node reachable from the internet so the AI agents
// it hosts can be called by anyone:
//
//  1. Port mapping: ask the router to forward the P2P port (UPnP IGD, or
//     NAT-PMP/PCP-style on Apple and many other routers). Works on most home
//     routers with no setup.
//  2. Reachability check: a peer dials back to confirm the port really is open
//     (catches carrier-grade NAT, firewalls and routers that ignore UPnP).
//  3. Relays: if the node still can't be reached, it keeps an outbound
//     connection to a public relay node, which forwards agent requests to it.
//     Every node behind any NAT can host agents this way.
//
// Only the standard library is used.
package nat

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Mapping is a port forwarded by the router.
type Mapping struct {
	Method     string // "upnp" | "natpmp"
	ExternalIP net.IP
	Port       int
	close      func()
}

// Close removes the mapping from the router (best effort).
func (m *Mapping) Close() {
	if m != nil && m.close != nil {
		m.close()
	}
}

// localIP is the address of the interface that routes to the internet.
func localIP() (net.IP, error) {
	c, err := net.Dial("udp4", "198.51.100.1:9") // no packet is sent
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP, nil
}

// IsPublic reports whether ip is routable on the internet (not private,
// loopback, link-local or carrier-grade NAT 100.64.0.0/10).
func IsPublic(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64 {
		return false
	}
	return true
}

// MapPort tries UPnP, then NAT-PMP, to forward TCP `port` to this computer
// for `lease`. The mapping is renewed until ctx ends.
func MapPort(ctx context.Context, port int, lease time.Duration, desc string) (*Mapping, error) {
	lip, err := localIP()
	if err != nil {
		return nil, err
	}
	var errs []string
	if m, err := mapUPnP(ctx, lip, port, lease, desc); err == nil {
		return m, nil
	} else {
		errs = append(errs, "UPnP: "+err.Error())
	}
	for _, gw := range gateways(lip) {
		if m, err := mapNATPMP(ctx, gw, port, lease); err == nil {
			return m, nil
		} else {
			errs = append(errs, "NAT-PMP "+gw.String()+": "+err.Error())
		}
	}
	return nil, errors.New(strings.Join(errs, "; "))
}

// ---- UPnP Internet Gateway Device ---------------------------------------------

var igdTargets = []string{
	"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
	"urn:schemas-upnp-org:service:WANIPConnection:1",
}

// discoverIGD sends SSDP M-SEARCH and returns device description URLs.
func discoverIGD(ctx context.Context, lip net.IP) []string {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: lip})
	if err != nil {
		return nil
	}
	defer conn.Close()
	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	for _, st := range igdTargets {
		msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: " + st + "\r\n\r\n"
		_, _ = conn.WriteToUDP([]byte(msg), dst)
	}
	deadline := time.Now().Add(3 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	seen := map[string]bool{}
	var out []string
	buf := make([]byte, 4096)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return out
		}
		for _, line := range strings.Split(string(buf[:n]), "\r\n") {
			k, v, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(strings.TrimSpace(k), "location") {
				if loc := strings.TrimSpace(v); !seen[loc] {
					seen[loc] = true
					out = append(out, loc)
				}
			}
		}
	}
}

type upnpService struct {
	Type    string `xml:"serviceType"`
	Control string `xml:"controlURL"`
}

type upnpDevice struct {
	Services []upnpService `xml:"serviceList>service"`
	Devices  []upnpDevice  `xml:"deviceList>device"`
}

func (d upnpDevice) find() (upnpService, bool) {
	for _, s := range d.Services {
		if strings.Contains(s.Type, "WANIPConnection") || strings.Contains(s.Type, "WANPPPConnection") {
			return s, true
		}
	}
	for _, c := range d.Devices {
		if s, ok := c.find(); ok {
			return s, true
		}
	}
	return upnpService{}, false
}

// igdControl reads a device description and returns the WAN connection
// service's type and absolute control URL.
func igdControl(ctx context.Context, location string) (string, string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", location, nil)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var root struct {
		Device upnpDevice `xml:"device"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&root); err != nil {
		return "", "", err
	}
	s, ok := root.Device.find()
	if !ok {
		return "", "", errors.New("no WAN connection service")
	}
	base, _ := url.Parse(location)
	ctl, err := base.Parse(strings.TrimSpace(s.Control))
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(s.Type), ctl.String(), nil
}

func soap(ctx context.Context, control, service, action, args string) (string, error) {
	body := `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` +
		`<s:Body><u:` + action + ` xmlns:u="` + service + `">` + args + `</u:` + action + `></s:Body></s:Envelope>`
	req, _ := http.NewRequestWithContext(ctx, "POST", control, strings.NewReader(body))
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+service+`#`+action+`"`)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != 200 {
		desc := between(string(b), "errorDescription>", "</")
		return "", fmt.Errorf("%s: %s %s", action, resp.Status, desc)
	}
	return string(b), nil
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return ""
}

func mapUPnP(ctx context.Context, lip net.IP, port int, lease time.Duration, desc string) (*Mapping, error) {
	locs := discoverIGD(ctx, lip)
	if len(locs) == 0 {
		return nil, errors.New("no UPnP router found")
	}
	var last error
	for _, loc := range locs {
		m, err := mapAt(ctx, loc, lip, port, lease, desc)
		if err == nil {
			return m, nil
		}
		last = err
	}
	return nil, last
}

// mapAt adds the mapping through the IGD described at location.
func mapAt(ctx context.Context, location string, lip net.IP, port int, lease time.Duration, desc string) (*Mapping, error) {
	svc, ctl, err := igdControl(ctx, location)
	if err != nil {
		return nil, err
	}
	add := func(ctx context.Context, secs int) error {
		_, err := soap(ctx, ctl, svc, "AddPortMapping", fmt.Sprintf(
			"<NewRemoteHost></NewRemoteHost><NewExternalPort>%d</NewExternalPort><NewProtocol>TCP</NewProtocol>"+
				"<NewInternalPort>%d</NewInternalPort><NewInternalClient>%s</NewInternalClient><NewEnabled>1</NewEnabled>"+
				"<NewPortMappingDescription>%s</NewPortMappingDescription><NewLeaseDuration>%d</NewLeaseDuration>",
			port, port, lip, desc, secs))
		return err
	}
	if err := add(ctx, int(lease.Seconds())); err != nil {
		if err2 := add(ctx, 0); err2 != nil { // some routers only accept permanent mappings
			return nil, err
		}
	}
	res, err := soap(ctx, ctl, svc, "GetExternalIPAddress", "")
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(strings.TrimSpace(between(res, "NewExternalIPAddress>", "</")))
	if ip == nil {
		return nil, errors.New("router did not report its external address")
	}
	rctx, cancel := context.WithCancel(context.Background())
	go func() { // renew until Close
		t := time.NewTicker(lease / 2)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
				c, cc := context.WithTimeout(rctx, 10*time.Second)
				_ = add(c, int(lease.Seconds()))
				cc()
			}
		}
	}()
	return &Mapping{Method: "upnp", ExternalIP: ip, Port: port, close: func() {
		cancel()
		c, cc := context.WithTimeout(context.Background(), 3*time.Second)
		defer cc()
		_, _ = soap(c, ctl, svc, "DeletePortMapping",
			fmt.Sprintf("<NewRemoteHost></NewRemoteHost><NewExternalPort>%d</NewExternalPort><NewProtocol>TCP</NewProtocol>", port))
	}}, nil
}

// ---- NAT-PMP (RFC 6886) ----------------------------------------------------------

// gateways guesses the default gateway: from the routing table on Linux,
// otherwise the .1 address of the local /24 (true for most home routers).
func gateways(lip net.IP) []net.IP {
	var out []net.IP
	if b, err := os.ReadFile("/proc/net/route"); err == nil {
		for _, line := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) > 2 && f[1] == "00000000" {
				var g [4]byte
				var v uint32
				if _, err := fmt.Sscanf(f[2], "%x", &v); err == nil && v != 0 {
					binary.LittleEndian.PutUint32(g[:], v)
					out = append(out, net.IPv4(g[0], g[1], g[2], g[3]))
				}
			}
		}
	}
	if v4 := lip.To4(); v4 != nil {
		guess := net.IPv4(v4[0], v4[1], v4[2], 1)
		if len(out) == 0 || !out[0].Equal(guess) {
			out = append(out, guess)
		}
	}
	return out
}

func pmpRequest(gw string, req []byte, respLen int) ([]byte, error) {
	conn, err := net.Dial("udp4", gw)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	buf := make([]byte, 64)
	wait := 250 * time.Millisecond
	for i := 0; i < 4; i++ { // RFC 6886 retransmission (shortened)
		if _, err := conn.Write(req); err != nil {
			return nil, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		n, err := conn.Read(buf)
		if err == nil && n >= respLen && buf[0] == 0 && buf[1] == req[1]+128 {
			if code := binary.BigEndian.Uint16(buf[2:4]); code != 0 {
				return nil, fmt.Errorf("result code %d", code)
			}
			return buf[:n], nil
		}
		wait *= 2
	}
	return nil, errors.New("no answer")
}

func mapNATPMP(ctx context.Context, gwIP net.IP, port int, lease time.Duration) (*Mapping, error) {
	return mapNATPMPAt(ctx, net.JoinHostPort(gwIP.String(), "5351"), port, lease)
}

func mapNATPMPAt(ctx context.Context, gw string, port int, lease time.Duration) (*Mapping, error) {
	r, err := pmpRequest(gw, []byte{0, 0}, 12)
	if err != nil {
		return nil, err
	}
	ip := net.IPv4(r[8], r[9], r[10], r[11])
	mapReq := func(secs uint32) error {
		req := make([]byte, 12)
		req[1] = 2 // map TCP
		binary.BigEndian.PutUint16(req[4:], uint16(port))
		binary.BigEndian.PutUint16(req[6:], uint16(port))
		binary.BigEndian.PutUint32(req[8:], secs)
		resp, err := pmpRequest(gw, req, 16)
		if err != nil {
			return err
		}
		if secs > 0 && binary.BigEndian.Uint16(resp[10:12]) != uint16(port) {
			return errors.New("router assigned a different external port")
		}
		return nil
	}
	if err := mapReq(uint32(lease.Seconds())); err != nil {
		return nil, err
	}
	rctx, cancel := context.WithCancel(context.Background())
	go func() {
		t := time.NewTicker(lease / 2)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
				_ = mapReq(uint32(lease.Seconds()))
			}
		}
	}()
	return &Mapping{Method: "natpmp", ExternalIP: ip, Port: port, close: func() { cancel(); _ = mapReq(0) }}, nil
}
