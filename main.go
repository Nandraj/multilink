package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	cmd.Start()
}

// guard blocks other websites from driving the local API (DNS rebinding / CSRF).
func guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "forbidden", 403)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "forbidden", 403)
				return
			}
		}
		next(w, r)
	}
}

func main() {
	home, _ := os.UserHomeDir()
	port := flag.Int("port", 8899, "dashboard port")
	dir := flag.String("dir", filepath.Join(home, "Downloads"), "download folder")
	proxyPort := flag.Int("proxy-port", 1080, "local SOCKS5/HTTP proxy port for other apps (0 = off)")
	noBrowser := flag.Bool("no-browser", false, "don't open the dashboard automatically")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: multilink [flags] [URL ...]\n\nDownloads files over all your network connections at once.")
		flag.PrintDefaults()
	}
	flag.Parse()

	mgr := NewManager()
	eng := NewEngine(mgr, *dir)

	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		n := 0
		for range t.C {
			eng.Sample(0.5)
			if n++; n%6 == 0 {
				mgr.Refresh()
			}
		}
	}()

	proxyAddr := ""
	if *proxyPort > 0 {
		pl, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*proxyPort))
		if err != nil {
			fmt.Fprintln(os.Stderr, "proxy disabled:", err)
		} else {
			proxyAddr = pl.Addr().String()
			go mgr.ServeProxy(pl)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	}))
	mux.HandleFunc("/api/state", guard(func(w http.ResponseWriter, r *http.Request) {
		ifs := mgr.View()
		var total float64
		for _, i := range ifs {
			total += i.Speed
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ifaces": ifs, "downloads": eng.Views(), "total": total, "dir": *dir, "proxy": proxyAddr})
	}))
	mux.HandleFunc("/api/add", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "POST only", 405)
			return
		}
		var body struct{ URL string }
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		if _, err := eng.Add(body.URL); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("/api/cancel", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			id, _ := strconv.Atoi(r.URL.Query().Get("id"))
			eng.Cancel(id)
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("/api/toggle", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			mgr.Toggle(r.URL.Query().Get("name"))
		}
		w.WriteHeader(204)
	}))

	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	u := "http://" + ln.Addr().String()
	fmt.Println("multilink dashboard:", u)
	fmt.Println("saving to:", *dir)
	if proxyAddr != "" {
		fmt.Println("proxy for other apps (SOCKS5 + HTTP):", proxyAddr)
	}
	fmt.Println("connections found:")
	for _, i := range mgr.View() {
		fmt.Printf("  %-10s %-8s %-16s %s\n", i.Name, i.Kind, i.IP, i.Label)
	}
	for _, a := range flag.Args() {
		if _, err := eng.Add(a); err != nil {
			fmt.Fprintln(os.Stderr, a+":", err)
		}
	}
	if !*noBrowser {
		openBrowser(u)
	}
	if err := http.Serve(ln, mux); err != nil && !strings.Contains(err.Error(), "closed") {
		fmt.Fprintln(os.Stderr, err)
	}
}
