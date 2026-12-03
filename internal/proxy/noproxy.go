package proxy

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// noProxy is NO_PROXY read twice, as Go's net/http reads it and as 0.8
// (undici 7) read it. A host goes direct when either reading covers it:
// each list is read whole by its own rules and only the answers are
// combined, so nothing that went direct under either goes through the
// proxy, and nothing goes direct that neither sent direct.
type noProxy struct {
	std    goNoProxy
	undici undiciNoProxy
}

func parseNoProxy(list string) noProxy {
	return noProxy{std: parseGoNoProxy(list), undici: parseUndiciNoProxy(list)}
}

// covers is whether NO_PROXY sends a request to u direct.
func (n noProxy) covers(u *url.URL) bool {
	port := cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
	host := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(host)
	// Go compares the address's bytes, so a zone (fe80::1%eth0) does not
	// keep it out of a range.
	if n.std.covers(host, port, ip.WithZone("").Unmap(), err == nil) {
		return true
	}
	// undici reads the host as a WHATWG URL writes it: an IPv6 address in
	// brackets, an IPv4-mapped one in hex (::ffff:a01:203, where netip
	// writes ::ffff:10.1.2.3), the port as a number. A WHATWG URL has no
	// IPv6 zone, so 0.8 never sent such a request.
	switch {
	case err == nil && ip.Zone() != "":
		return false
	case err == nil && ip.Is4In6():
		b := ip.As16()
		host = fmt.Sprintf("[::ffff:%x:%x]", uint16(b[12])<<8|uint16(b[13]), uint16(b[14])<<8|uint16(b[15]))
	case err == nil && ip.Is6():
		host = "[" + ip.String() + "]"
	}
	p, err := strconv.Atoi(port)
	return err == nil && n.undici.covers(host, p)
}

// goNoProxy is NO_PROXY as golang.org/x/net/http/httpproxy reads it,
// without its IDNA mapping (a domain outside ASCII is listed as the URL
// writes it): entries separated by commas; * for every host; an IP address
// or a CIDR range, an IPv4-mapped range read as IPv4; a domain, which
// covers its subdomains, and itself unless it starts with . or *.; an
// optional :port, compared as text.
type goNoProxy struct {
	all     bool
	ips     []ipEntry
	domains []domainEntry
}

type ipEntry struct {
	prefix netip.Prefix // a single address is a full-length prefix
	port   string
}

type domainEntry struct {
	suffix string // starts with a dot
	port   string
	apex   bool // the domain itself matches too
}

func parseGoNoProxy(list string) goNoProxy {
	var n goNoProxy
	for _, p := range strings.Split(list, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if p == "*" {
			return goNoProxy{all: true}
		}
		if prefix, err := netip.ParsePrefix(p); err == nil {
			// net.IPNet.Contains reads ::ffff:10.0.0.0/104 as 10.0.0.0/8.
			if a := prefix.Addr(); a.Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(a.Unmap(), prefix.Bits()-96)
			}
			n.ips = append(n.ips, ipEntry{prefix: prefix.Masked()})
			continue
		}
		host, port, err := net.SplitHostPort(p)
		if err != nil {
			host, port = p, ""
		} else if host == "" {
			continue
		}
		// net.ParseIP takes no zone: Go reads fe80::1%eth0 as a domain.
		if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			n.ips = append(n.ips, ipEntry{prefix: netip.PrefixFrom(ip, ip.BitLen()), port: port})
			continue
		}
		if strings.HasPrefix(host, "*.") {
			host = host[1:]
		}
		apex := !strings.HasPrefix(host, ".")
		if apex {
			host = "." + host
		}
		n.domains = append(n.domains, domainEntry{suffix: host, port: port, apex: apex})
	}
	return n
}

// covers is whether the list sends host:port direct; ip is host, an
// IPv4-mapped address unmapped, when isIP.
func (n goNoProxy) covers(host, port string, ip netip.Addr, isIP bool) bool {
	if n.all {
		return true
	}
	if isIP {
		for _, e := range n.ips {
			if e.prefix.Contains(ip) && (e.port == "" || e.port == port) {
				return true
			}
		}
		return false
	}
	for _, e := range n.domains {
		if (strings.HasSuffix(host, e.suffix) || (e.apex && host == e.suffix[1:])) && (e.port == "" || e.port == port) {
			return true
		}
	}
	return false
}

// undiciNoProxy is NO_PROXY as 0.8's undici 7 EnvHttpProxyAgent reads it:
// entries separated by commas or white space; * for every host only as the
// whole value; an entry with a leading . or *. read without it; each entry
// a host compared as text, which covers itself and its subdomains, with an
// optional :port compared as a number.
type undiciNoProxy struct {
	all     bool
	entries []undiciEntry
}

type undiciEntry struct {
	host string
	port int // 0: any
}

var undiciPort = regexp.MustCompile(`^(.+):(\d+)$`)

func parseUndiciNoProxy(list string) undiciNoProxy {
	if list == "*" {
		return undiciNoProxy{all: true}
	}
	var n undiciNoProxy
	for _, e := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		host, port := e, 0
		if m := undiciPort.FindStringSubmatch(e); m != nil {
			p, err := strconv.Atoi(m[2])
			if err != nil {
				continue // a port no URL has
			}
			host, port = m[1], p
		}
		if strings.HasPrefix(host, "*.") {
			host = host[2:]
		} else if strings.HasPrefix(host, ".") {
			host = host[1:]
		}
		n.entries = append(n.entries, undiciEntry{host: strings.ToLower(host), port: port})
	}
	return n
}

func (n undiciNoProxy) covers(host string, port int) bool {
	if n.all {
		return true
	}
	for _, e := range n.entries {
		if e.port != 0 && e.port != port {
			continue
		}
		if host == e.host || strings.HasSuffix(host, "."+e.host) {
			return true
		}
	}
	return false
}
