//go:build linux

package main

import (
	"net"
	"syscall"
)

// bindControl pins a socket to one network interface (SO_BINDTODEVICE).
// On kernels < 5.7 this needs root / CAP_NET_RAW; otherwise it works unprivileged.
func bindControl(ifc *net.Interface) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, ifc.Name)
		})
		if err != nil {
			return err
		}
		return serr
	}
}
