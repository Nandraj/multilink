//go:build darwin

package main

import (
	"net"
	"syscall"
)

const ipBoundIf = 25 // IP_BOUND_IF

// bindControl pins a socket to one network interface (IP_BOUND_IF), no root needed.
func bindControl(ifc *net.Interface) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, ipBoundIf, ifc.Index)
		})
		if err != nil {
			return err
		}
		return serr
	}
}
