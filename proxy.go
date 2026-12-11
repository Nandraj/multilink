package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// pick chooses the enabled interface with the most spare capacity:
// fewest open connections relative to its measured speed. Fast links get more connections.
func (m *Manager) pick(skip map[string]bool) *Iface {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *Iface
	bestScore := 0.0
	for _, i := range m.ifaces {
		if !i.Enabled || skip[i.Name] || i.dialer == nil {
			continue
		}
		score := float64(i.Active.Load()+1) / (2*1024*1024 + i.Speed)
		if i.Active.Load() == 0 {
			score = 0 // a link with no connections always goes first, so every link gets used and measured
		}
		if best == nil || score < bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

type countConn struct {
	net.Conn
	ifc    *Iface
	closed atomic.Bool
}

func (c *countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.ifc.Bytes.Add(int64(n))
	return n, err
}
func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.ifc.Bytes.Add(int64(n))
	return n, err
}
func (c *countConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.ifc.Active.Add(-1)
	}
	return c.Conn.Close()
}

// dialBest opens a connection to addr through the best interface, falling back to the others on failure.
func (m *Manager) dialBest(ctx context.Context, addr string) (net.Conn, error) {
	skip := map[string]bool{}
	var last error = errors.New("no active network interface")
	for {
		ifc := m.pick(skip)
		if ifc == nil {
			return nil, last
		}
		ifc.Active.Add(1) // reserve so parallel dials spread out
		c, err := ifc.dialer.DialContext(ctx, "tcp4", addr)
		if err != nil {
			ifc.Active.Add(-1)
			skip[ifc.Name] = true
			last = err
			continue
		}
		return &countConn{Conn: c, ifc: ifc}, nil
	}
}

func pipe(client io.Reader, clientW net.Conn, remote net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	half := func(dst net.Conn, src io.Reader) {
		defer wg.Done()
		io.Copy(dst, src)
		if tc, ok := dst.(*countConn); ok {
			if t, ok := tc.Conn.(*net.TCPConn); ok {
				t.CloseWrite()
				return
			}
		}
		if t, ok := dst.(*net.TCPConn); ok {
			t.CloseWrite()
		}
	}
	go half(remote, client)
	go half(clientW, remote)
	wg.Wait()
	remote.Close()
	clientW.Close()
}

// ServeProxy runs a combined SOCKS5 + HTTP(S) proxy that spreads new connections over all links.
func (m *Manager) ServeProxy(ln net.Listener) {
	tr := &http.Transport{
		DialContext:        func(ctx context.Context, _, addr string) (net.Conn, error) { return m.dialBest(ctx, addr) },
		DisableCompression: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second,
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go m.handleProxy(c, tr)
	}
}

func (m *Manager) handleProxy(c net.Conn, tr *http.Transport) {
	br := bufio.NewReader(c)
	b, err := br.Peek(1)
	if err != nil {
		c.Close()
		return
	}
	if b[0] == 5 {
		m.socks5(c, br)
	} else {
		m.httpProxy(c, br, tr)
	}
}

func (m *Manager) socks5(c net.Conn, br *bufio.Reader) {
	defer c.Close()
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return
	}
	if _, err := io.ReadFull(br, make([]byte, hdr[1])); err != nil {
		return
	}
	c.Write([]byte{5, 0})
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil || req[1] != 1 {
		c.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	var host string
	switch req[3] {
	case 1:
		ip := make([]byte, 4)
		io.ReadFull(br, ip)
		host = net.IP(ip).String()
	case 4:
		ip := make([]byte, 16)
		io.ReadFull(br, ip)
		host = net.IP(ip).String()
	case 3:
		l, _ := br.ReadByte()
		name := make([]byte, l)
		io.ReadFull(br, name)
		host = string(name)
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(br, pb); err != nil {
		return
	}
	port := int(pb[0])<<8 | int(pb[1])
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	remote, err := m.dialBest(ctx, net.JoinHostPort(host, strconv.Itoa(port)))
	cancel()
	if err != nil {
		c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	pipe(br, c, remote)
}

func (m *Manager) httpProxy(c net.Conn, br *bufio.Reader, tr *http.Transport) {
	defer c.Close()
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if req.Method == http.MethodConnect {
			addr := req.Host
			if _, _, err := net.SplitHostPort(addr); err != nil {
				addr = net.JoinHostPort(addr, "443")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			remote, err := m.dialBest(ctx, addr)
			cancel()
			if err != nil {
				io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
				return
			}
			io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
			pipe(br, c, remote)
			return
		}
		req.RequestURI = ""
		req.Header.Del("Proxy-Connection")
		resp, err := tr.RoundTrip(req)
		if err != nil {
			io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		werr := resp.Write(c)
		resp.Body.Close()
		if werr != nil || req.Close || resp.Close {
			return
		}
	}
}
