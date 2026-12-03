package proxy

import (
	"net"
	"net/netip"
	"strings"
)

// noProxy is NO_PROXY read as Go's net/http reads it
// (golang.org/x/net/http/httpproxy, without its IDNA mapping): entries
// separated by commas; * for every host; an IP address or a CIDR range; a
// domain, which covers its subdomains too, with an optional leading . or *.;
// and an optional :port on an address or a domain. The matching is the
// same; only the module is not a dependency.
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
	// suffix starts with a dot.
	suffix string
	port   string
	// apex is whether the domain itself matches, not only its subdomains:
	// true unless the entry started with a dot.
	apex bool
}

func parseNoProxy(list string) noProxy {
	var n noProxy
	for _, p := range strings.Split(list, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if p == "*" {
			return noProxy{all: true}
		}
		if prefix, err := netip.ParsePrefix(p); err == nil {
			n.ips = append(n.ips, ipEntry{prefix: prefix.Masked()})
			continue
		}
		host, port, err := net.SplitHostPort(p)
		if err != nil {
			host, port = p, ""
		} else if host == "" {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil {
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
		if (strings.HasSuffix(host, e.suffix) || (e.apex && host == e.suffix[1:])) && (e.port == "" || e.port == port) {
			return true
		}
	}
	return false
}
