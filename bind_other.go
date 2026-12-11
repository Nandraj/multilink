//go:build !linux && !darwin && !windows

package main

import (
	"net"
	"syscall"
)

func bindControl(ifc *net.Interface) func(network, address string, c syscall.RawConn) error {
	return nil // falls back to source-IP binding only
}
