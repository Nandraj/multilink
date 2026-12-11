# multilink

Use **several internet connections at the same time**: Wi-Fi + Ethernet + a phone's USB hotspot, and so on.
A small, dependency-free program for **macOS, Windows and Linux** with a live dashboard that shows every
connection's speed and the total.

Inspired by [Plexo](https://github.com/anmolkapil/plexo), but working on the computer instead of the phone.

## What it does

multilink has two modes, and both run together when you start it:

| Mode | What you do | What you get |
|---|---|---|
| **Download manager** | Paste a link into the dashboard | The file is split into chunks fetched over all connections at once. Faster links automatically take more chunks. |
| **Local proxy** (`127.0.0.1:1080`, SOCKS5 + HTTP) | Point any app at it (browser, video player, AI tool, `curl`...) | Every new connection the app opens is sent over the best available link. |

The dashboard (`http://127.0.0.1:8899`) shows each connection's type, IP, live speed, open connections and
bytes carried, the total speed with a graph, and an on/off switch per connection.

### What it can and can't do

- It uses connections your OS already has **up**. It does not join networks for you.
- Traffic is really pinned to each network card (macOS `IP_BOUND_IF`, Linux `SO_BINDTODEVICE`, Windows `IP_UNICAST_IF`), so it doesn't depend on your OS's default route.
- **One single TCP connection cannot be split across links** without a server on the other end. An app that uses one connection for everything (some big single-file downloads) stays on one link. Streaming and parallel downloaders (many connections) spread well. For big files, use the dashboard's download box, which splits them itself.
- The download box needs the server to support HTTP Range requests; otherwise it falls back to one connection.
- IPv4 only for now.

## Install

Needs [Go](https://go.dev/dl/) 1.21 or newer (only to build). The result is a single file with no dependencies.

```sh
git clone <this repo>
cd <this repo>
go build -o multilink .
```

Cross-compile for other systems:

```sh
GOOS=windows GOARCH=amd64 go build -o multilink.exe .
GOOS=linux   GOARCH=amd64 go build -o multilink-linux .
GOOS=darwin  GOARCH=arm64 go build -o multilink-mac .
```

## Use it

```sh
./multilink                          # starts, opens the dashboard in your browser
./multilink https://host/big.iso     # also starts a download straight away
```

| Flag | Default | Meaning |
|---|---|---|
| `-dir` | `~/Downloads` | where downloads are saved |
| `-port` | `8899` | dashboard port |
| `-proxy-port` | `1080` | local proxy port (`0` turns it off) |
| `-no-browser` | off | don't open the browser automatically |

### 1. Get more than one connection

| Combination | How |
|---|---|
| Wi-Fi + Ethernet | Connect both. |
| Wi-Fi + iPhone | Turn on Personal Hotspot, plug the iPhone in by USB and tap Trust (works natively on macOS and Windows with iTunes/Apple drivers). |
| Wi-Fi + Android | Plug in by USB and enable USB tethering (Windows and Linux work out of the box; macOS needs a third-party driver and often fails). |
| Two Wi-Fi networks | A laptop's Wi-Fi radio joins one network at a time. Add a USB Wi-Fi adapter for each extra network (check OS driver support first). |

Connections show up in the dashboard within a few seconds of being plugged in.

### 2. Download big files

Paste the link into the dashboard and press Download. The coloured bar shows how much each connection carried.

### 3. Use other apps (browsers, video, AI model downloads)

Keep multilink running and point the app at `127.0.0.1:1080`.

**Terminal apps** (`curl`, `git`, many CLIs):

```sh
export HTTPS_PROXY=http://127.0.0.1:1080 HTTP_PROXY=http://127.0.0.1:1080
# or, for tools that support SOCKS:
export ALL_PROXY=socks5h://127.0.0.1:1080
```

**Safari / system-wide on macOS** (also affects Chrome and other apps that follow system settings):

```sh
networksetup -setsocksfirewallproxy Wi-Fi 127.0.0.1 1080     # on
networksetup -setsocksfirewallproxystate Wi-Fi off           # off - do this before quitting multilink!
```

Or: System Settings → Network → Wi-Fi → Details → Proxies → SOCKS proxy.

**Windows:** Settings → Network & Internet → Proxy → Manual proxy setup → `127.0.0.1`, port `1080`.
**Linux (GNOME):** Settings → Network → Network Proxy → Manual → SOCKS Host `127.0.0.1` `1080`.
**Firefox:** Settings → Network Settings → Manual proxy → SOCKS Host `127.0.0.1` `1080`, SOCKS v5.

> If a system proxy is on while multilink is not running, apps that follow it will lose connectivity. Turn it off first.

## Troubleshooting

- **A connection isn't listed:** it must be up and have an IPv4 address. Virtual interfaces (VPNs, Docker, bridges, `utun*`) are hidden on purpose.
- **A listed connection isn't used:** check it has working internet (`curl --interface <name> https://example.com`) and that the app really goes through the proxy (the "open conns" counter should rise).
- **Linux, kernels older than 5.7:** pinning to an interface needs root (`sudo ./multilink`).
- **Port in use:** pass `-port` / `-proxy-port` with other numbers.

## Security

The dashboard and proxy listen on `127.0.0.1` only, and the dashboard rejects requests that come from other websites.
There is no authentication, so don't expose these ports to a network.

## How it works

`ifaces.go` finds usable interfaces and builds a dialer per interface. `bind_*.go` hold the per-OS socket pinning.
`downloader.go` does chunked Range downloads with per-connection workers, retries and stall detection.
`proxy.go` is the SOCKS5/HTTP proxy that picks the link with the most spare capacity for each new connection.
`web/index.html` is the dashboard (embedded into the binary).

## Status

Tested on macOS (Apple Silicon) with Wi-Fi and an iPhone USB hotspot. The Windows and Linux builds compile but
have not been tested on real hardware yet. Issues and pull requests welcome.

## License

MIT, see [LICENSE](LICENSE).
