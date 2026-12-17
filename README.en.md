# Nebula for Synology (DSM 7.2+)

[Deutsch](README.md) · **English**

Synology package for [Nebula](https://github.com/slackhq/nebula) 1.12 with a web interface on **port 4243** (no password).
The package runs entirely as its own package user `nebula`. It works without a TUN device and without a task in the Task Scheduler.

![Web interface of the package: Nebula version, lighthouse ping, connected clients and port forwards](docs/screenshot-en.png)

## Features

- Upload or paste config.yml, check it (like `nebula -test`), install it and restart Nebula
- Optionally upload ca.crt, host.crt and host.key; one click inserts their paths into the config
- Shows the Nebula version, this node (name, IP, groups), the **ping to each lighthouse** and the
  **connected clients with their connection type: direct, relay or connecting**
- **Port forwards:** Nebula IP:port → service on the NAS (defaults: DSM 5000/5001 and SMB 445; SSH 22 prepared but disabled)
- Start, stop, restart, live log and automatic restart after errors
- Interface in German and English (button in the top right corner; defaults to the browser language)

## How it works

Nebula is built into the `nebula-webui` program as a Go library and runs with its own network stack (gVisor) instead of a
virtual network interface. As a result:

| works | does not work |
|---|---|
| Other devices reach forwarded TCP services of the NAS through its Nebula IP | The NAS itself cannot open connections to other Nebula devices (e.g. Hyper Backup over Nebula) |
| Ping to the Nebula IP of the NAS | UDP services on the Nebula IP of the NAS |
| Lighthouse, relay and NAT traversal as usual | Ping to devices in the LAN behind the NAS |
| Access to the LAN behind the NAS (TCP and UDP, see below) | `tun.unsafe_routes` in the config of the NAS itself |

The Nebula firewall (`firewall.inbound` in config.yml) must allow the forwarded ports. In DSM, forwarded connections
appear to come from 127.0.0.1.

### Access to the NAS network (subnet routing)

Other Nebula devices can reach devices in the LAN of the NAS through the NAS, e.g. `192.168.1.0/24`. To set this up:

1. **Certificate of the NAS** with the LAN as an "unsafe network":
   `nebula-cert sign -name synology -networks 10.42.0.10/24 -unsafe-networks 192.168.1.0/24`
2. **Firewall of the NAS:** a rule in `firewall.inbound` needs `local_cidr` with the LAN, e.g.
   `- { port: any, proto: any, group: laptops, local_cidr: 192.168.1.0/24 }`
3. **Config of the other devices:** route the LAN through the Nebula IP of the NAS under `tun.unsafe_routes`:
   `- { route: 192.168.1.0/24, via: 10.42.0.10 }`

The NAS accepts TCP and UDP connections to these addresses and opens them to the target in the LAN itself. In the LAN they
therefore come from the LAN IP of the NAS, so the router needs no return route. Ping (ICMP) into the LAN does not work. The
interface shows the routed networks in the "This node" tile.

## Building

Requirements: Python 3.8+ and Go (version as stated in `webui/go.mod`). Go downloads the dependencies on the first build.

```powershell
python build.py                # all architectures
python build.py --arch amd64   # x86_64 only
python build.py --rev 8        # raise the revision so that DSM accepts the package as an update
```

Output: `dist/nebula-<arch>-<nebula-version>-<rev>.spk`

| `--arch` | Synology CPU |
|---|---|
| `amd64` | Intel/AMD (x86_64), most Plus models |
| `arm64` | Realtek RTD1296/1619B, Armada 37xx (e.g. DS220j, DS223) |
| `armv7` | Annapurna Alpine, Armada 38x |
| `386`   | older 32-bit Intel (evansport) |

## Installing

Ready-made packages are available on GitHub under **Releases**; alternatively, build them yourself (see above).

1. Package Center → **Manual Install** → choose the matching `.spk` and confirm the third-party notice.
2. Open `http://<NAS-IP>:4243` (or click "Open" in Package Center) and install your config.yml.
3. Forward UDP **4242** (or your `listen.port`) on your router to the NAS if it should be reachable directly.
4. Adjust the port forwards if needed. DSM is then reachable at, for example, `https://<Nebula-IP>:5001`.

If you are upgrading from an older version that used a setup script, you can delete its task in the Task Scheduler.

## Data

`/var/packages/nebula/var/`: `config/config.yml` (previous version: `config.yml.bak`), `pki/`, `forwards.json`, `nebula.log`, `webui.log`.

## Security

By design, the interface has **no password protection**. Anyone who can reach port 4243 can replace the configuration and change
the forwards. Therefore do not forward port 4243 to the internet, and consider restricting it to the LAN in the DSM firewall.

Requests that change something (POST/DELETE) require the `X-Nebula-UI` header. The interface sets it itself; other websites
cannot. This prevents a page open in your browser from secretly installing a configuration (CSRF protection).

## Development

```powershell
cd webui
go test ./...                                         # includes an end-to-end test with two Nebula nodes
$env:NEBULA_UI_ADDR="127.0.0.1:4243"; go test -run TestEndToEnd -timeout 15m .   # view the interface with real data
```

Publishing on GitHub and creating releases: see [GITHUB-ANLEITUNG.md](GITHUB-ANLEITUNG.md) (German).

## License

MIT, see [LICENSE](LICENSE). `webui/nebsvc` is a modified copy of `github.com/slackhq/nebula/service`
(MIT license, see `webui/nebsvc/LICENSE-nebula`), extended with ICMP ping. Nebula is a project by Slack/Defined Networking;
this package is not an official product of Nebula or Synology.
