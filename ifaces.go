package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Iface is one usable network connection (Wi-Fi, Ethernet, USB tether, ...).
type Iface struct {
	Name    string
	Label   string
	Kind    string // wifi | ethernet | usb | other
	IP      net.IP
	Index   int
	Enabled bool
	Speed   float64 // bytes/sec, smoothed
	Bytes   atomic.Int64
	last    int64
	client  *http.Client
	dialer  *net.Dialer
	Active  atomic.Int64 // open proxied connections
}

type IfaceView struct {
	Name    string  `json:"name"`
	Label   string  `json:"label"`
	Kind    string  `json:"kind"`
	IP      string  `json:"ip"`
	Enabled bool    `json:"enabled"`
	Speed   float64 `json:"speed"`
	Bytes   int64   `json:"bytes"`
	Conns   int64   `json:"conns"`
}

type Manager struct {
	mu     sync.Mutex
	ifaces map[string]*Iface
	labels map[string]string // darwin: device -> hardware port name
}

func NewManager() *Manager {
	m := &Manager{ifaces: map[string]*Iface{}}
	m.Refresh()
	return m
}

var skipPrefixes = []string{"lo", "docker", "veth", "br-", "virbr", "utun", "awdl", "llw", "bridge", "vmnet",
	"vboxnet", "anpi", "gif", "stf", "ap", "tun", "tap", "wg", "tailscale", "zt", "vEthernet", "Loopback", "ham"}

func skipName(n string) bool {
	for _, p := range skipPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

func (m *Manager) loadDarwinLabels() {
	m.labels = map[string]string{}
	out, err := exec.Command("networksetup", "-listallhardwareports").Output()
	if err != nil {
		return
	}
	var port string
	for _, ln := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(ln, "Hardware Port: "); ok {
			port = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(ln, "Device: "); ok {
			m.labels[strings.TrimSpace(v)] = port
		}
	}
}

func (m *Manager) describe(name string) (label, kind string) {
	label, kind = name, "ethernet"
	lower := strings.ToLower(name)
	switch runtime.GOOS {
	case "darwin":
		if m.labels == nil || m.labels[name] == "" {
			m.loadDarwinLabels()
		}
		if l := m.labels[name]; l != "" {
			label = l
			ll := strings.ToLower(l)
			switch {
			case strings.Contains(ll, "wi-fi"), strings.Contains(ll, "airport"):
				kind = "wifi"
			case strings.Contains(ll, "usb"), strings.Contains(ll, "iphone"), strings.Contains(ll, "android"), strings.Contains(ll, "rndis"):
				kind = "usb"
			}
		}
	case "linux":
		base := filepath.Join("/sys/class/net", name)
		if _, err := os.Stat(filepath.Join(base, "wireless")); err == nil {
			kind = "wifi"
		} else if p, err := filepath.EvalSymlinks(base); err == nil && strings.Contains(p, "/usb") {
			kind = "usb"
		}
	default: // windows & others: names are friendly ("Wi-Fi", "Ethernet 2")
		switch {
		case strings.Contains(lower, "wi-fi"), strings.Contains(lower, "wlan"), strings.Contains(lower, "wireless"):
			kind = "wifi"
		case strings.Contains(lower, "usb"), strings.Contains(lower, "rndis"), strings.Contains(lower, "remote ndis"):
			kind = "usb"
		}
	}
	return
}

func newClient(ifc *net.Interface, ip net.IP) (*http.Client, *net.Dialer) {
	d := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		LocalAddr: &net.TCPAddr{IP: ip},
		Control:   bindControl(ifc),
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", addr)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConnsPerHost:   8,
		DisableCompression:    true,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{}, // HTTP/1.1 only: one TCP stream per chunk
	}
	return &http.Client{Transport: tr}, d
}

// Refresh re-scans the machine for usable interfaces.
func (m *Manager) Refresh() {
	list, err := net.Interfaces()
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	for i := range list {
		ifc := list[i]
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || skipName(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		var ip net.IP
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if v4 := ipn.IP.To4(); v4 != nil && !v4.IsLinkLocalUnicast() && !v4.IsLoopback() {
					ip = v4
					break
				}
			}
		}
		if ip == nil {
			continue
		}
		seen[ifc.Name] = true
		cur := m.ifaces[ifc.Name]
		if cur == nil {
			label, kind := m.describe(ifc.Name)
			cur = &Iface{Name: ifc.Name, Label: label, Kind: kind, Enabled: true}
			m.ifaces[ifc.Name] = cur
		}
		if !cur.IP.Equal(ip) || cur.Index != ifc.Index || cur.client == nil {
			cur.IP, cur.Index = ip, ifc.Index
			cur.client, cur.dialer = newClient(&ifc, ip)
		}
	}
	for n := range m.ifaces {
		if !seen[n] {
			delete(m.ifaces, n)
		}
	}
}

func (m *Manager) sortedLocked() []*Iface {
	out := make([]*Iface, 0, len(m.ifaces))
	for _, i := range m.ifaces {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func (m *Manager) View() []IfaceView {
	m.mu.Lock()
	defer m.mu.Unlock()
	var v []IfaceView
	for _, i := range m.sortedLocked() {
		v = append(v, IfaceView{i.Name, i.Label, i.Kind, i.IP.String(), i.Enabled, i.Speed, i.Bytes.Load(), i.Active.Load()})
	}
	return v
}

// Active returns enabled interfaces.
func (m *Manager) Active() []*Iface {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Iface
	for _, i := range m.sortedLocked() {
		if i.Enabled {
			out = append(out, i)
		}
	}
	return out
}

// Client returns the HTTP client for an enabled interface, or nil.
func (m *Manager) Client(name string) *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.ifaces[name]; i != nil && i.Enabled {
		return i.client
	}
	return nil
}

func (m *Manager) Toggle(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.ifaces[name]; i != nil {
		i.Enabled = !i.Enabled
	}
}

// Sample updates smoothed speeds; dt in seconds.
func (m *Manager) Sample(dt float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, i := range m.ifaces {
		b := i.Bytes.Load()
		i.Speed = 0.6*float64(b-i.last)/dt + 0.4*i.Speed
		i.last = b
	}
}
