package proxy

import (
	"net"
	"net/netip"
	"strings"
	"unicode"
)

// noProxy is NO_PROXY read so that a host goes direct when either 0.8
// (undici) or Go's net/http (golang.org/x/net/http/httpproxy) would send it
// direct: entries separated by commas or white space; * for every host; an
// IP address or a CIDR range, an IPv6 one with or without brackets; a
// domain, with or without a leading . or *., which covers itself and its
// subdomains; an optional :port on an address or a domain. Go's IDNA
// mapping is not applied: a domain outside ASCII is listed as the URL
// writes it.
type noProxy struct {
	all     bool
	ips     []ipEntry
	domains []domainEntry
}

type ipEntry struct {
	prefix netip.Prefix // a single address is a full-length prefix
	port   string
}

type domainEntry struct {
	domain string
	port   string
}

func parseNoProxy(list string) noProxy {
	var n noProxy
	entries := strings.FieldsFunc(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	for _, p := range entries {
		p = strings.ToLower(p)
		if p == "*" {
			return noProxy{all: true}
		}
		if prefix, err := netip.ParsePrefix(p); err == nil {
			// Go reads ::ffff:10.0.0.0/104 as 10.0.0.0/8.
			if a := prefix.Addr(); a.Is4In6() && prefix.Bits() >= 96 {
				prefix = netip.PrefixFrom(a.Unmap(), prefix.Bits()-96)
			}
			n.ips = append(n.ips, ipEntry{prefix: prefix.Masked()})
			continue
		}
		host, port, err := net.SplitHostPort(p)
		if err != nil {
			host, port = strings.TrimSuffix(strings.TrimPrefix(p, "["), "]"), ""
		} else if host == "" {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			ip = ip.Unmap()
			n.ips = append(n.ips, ipEntry{prefix: netip.PrefixFrom(ip, ip.BitLen()), port: port})
			continue
		}
		host = strings.TrimPrefix(host, "*.")
		host = strings.TrimPrefix(host, ".")
		n.domains = append(n.domains, domainEntry{domain: host, port: port})
	}
	return n
}

// match is whether NO_PROXY sends host:port direct; ip is host, an
// IPv4-mapped address unmapped, when isIP.
func (n noProxy) match(host, port string, ip netip.Addr, isIP bool) bool {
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
		if (host == e.domain || strings.HasSuffix(host, "."+e.domain)) && (e.port == "" || e.port == port) {
			return true
		}
	}
	return false
}
