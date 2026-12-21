// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
)

// Return true if addr is an IPv4 or IPv6 address, with an optional port.
// IPv6 addresses with a port must be enclosed in brackets, as in [::1]:80
func is_ip_address(addr string) bool {
	if _, err := netip.ParseAddr(addr); err == nil {
		return true
	}
	if _, err := netip.ParseAddrPort(addr); err == nil {
		return true
	}
	if inner, found := strings.CutPrefix(addr, "["); found {
		if inner, found = strings.CutSuffix(inner, "]"); found {
			if a, err := netip.ParseAddr(inner); err == nil && a.Is6() {
				return true
			}
		}
	}
	return false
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

	if network == "tcp" || network == "tcp6" || network == "tcp4" {
		if is_ip_address(addr) {
			network = "ip"
		}
		return
	}
	if network == "ip" || network == "ip6" || network == "ip4" {
		if !is_ip_address(addr) {
			err = fmt.Errorf("Not a valid IP address: %#v. Cannot use: %s", addr, spec)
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
