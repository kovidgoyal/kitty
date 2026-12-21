// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
)

// Convert a TCP address of the form host:port to the form accepted by
// net.Dial. kitty also accepts IPv6 addresses not enclosed in brackets, such
// as ::1:1234, with the port being the part after the last colon, which
// net.Dial does not. Returns the host and the converted address.
func normalize_tcp_address(addr string) (host string, ans string, err error) {
	host, port, serr := net.SplitHostPort(addr)
	if serr != nil {
		idx := strings.LastIndexByte(addr, ':')
		if idx < 0 {
			return "", "", serr
		}
		host, port = addr[:idx], addr[idx+1:]
		if a, perr := netip.ParseAddr(host); perr != nil || !a.Is6() {
			return "", "", serr
		}
	}
	if _, perr := strconv.ParseUint(port, 10, 16); perr != nil {
		return "", "", fmt.Errorf("%#v is not a valid port number", port)
	}
	return host, net.JoinHostPort(host, port), nil
}

func ParseSocketAddress(spec string) (network string, addr string, err error) {
	network, addr, found := strings.Cut(spec, ":")
	if !found {
		err = fmt.Errorf("Invalid socket address: %s must be prefix by a protocol such as unix:", spec)
		return
	}
	if network == "unix" {
		if strings.HasPrefix(addr, "@") && runtime.GOOS != "linux" {
			err = fmt.Errorf("Abstract UNIX sockets are only supported on Linux. Cannot use: %s", spec)
		}
		return
	}

	switch network {
	case "tcp", "tcp4", "tcp6", "ip", "ip4", "ip6":
		host, naddr, nerr := normalize_tcp_address(addr)
		if nerr != nil {
			err = fmt.Errorf("Not a valid TCP address: %#v, it must be of the form host:port. Cannot use: %s. Error: %w", addr, spec, nerr)
			return
		}
		addr = naddr
		if strings.HasPrefix(network, "ip") {
			// ip networks are TCP connections to an IP address rather than a hostname
			if _, perr := netip.ParseAddr(host); perr != nil {
				err = fmt.Errorf("Not a valid IP address: %#v. Cannot use: %s", host, spec)
				return
			}
			network = "tcp" + network[2:]
		}
		return
	}
	if network == "fd" {
		fd := -1
		if fd, err = strconv.Atoi(addr); err != nil || fd < 0 {
			err = fmt.Errorf("Not a valid file descriptor number: %#v. Cannot use: %s", addr, spec)
		}
		return
	}
	err = fmt.Errorf("Unknown network type: %#v in socket address: %s", network, spec)
	return
}
