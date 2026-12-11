//go:build windows

package main

import (
	"net"
	"syscall"
)

const ipUnicastIf = 31 // IP_UNICAST_IF

func htonl(v uint32) uint32 {
	return (v&0xff)<<24 | (v&0xff00)<<8 | (v&0xff0000)>>8 | v>>24
}

// bindControl pins outgoing IPv4 traffic to one interface (IP_UNICAST_IF), no admin needed.
func bindControl(ifc *net.Interface) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, ipUnicastIf, int(htonl(uint32(ifc.Index))))
		})
		if err != nil {
			return err
		}
		return serr
	}
}
