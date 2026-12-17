# Nebula für Synology (DSM 7.2+)

**Deutsch** · [English](README.en.md)

Synology-Paket für [Nebula](https://github.com/slackhq/nebula) 1.12 mit Weboberfläche auf **Port 4243**.
Das Paket läuft vollständig als eigener Paket-Benutzer `nebula`.

![Weboberfläche des Pakets: Nebula-Version, Lighthouse-Ping, verbundene Clients und Port-Weiterleitungen](docs/screenshot-de.png)

## Funktionen

- config.yml hochladen oder einfügen, prüfen (wie `nebula -test`), installieren und Nebula neu starten
- Optional ca.crt, host.crt und host.key hochladen; die Pfade lassen sich per Knopf in die Config übernehmen
- Anzeige von Nebula-Version, eigenem Knoten (Name, IP, Gruppen), **Ping zu jedem Lighthouse** und
  **verbundenen Clients mit Verbindungsart Direkt, Relay oder Verbindet**
- **Port-Weiterleitungen:** Nebula-IP:Port → Dienst auf dem NAS (Standard: DSM 5000/5001 und SMB 445; SSH 22 vorbereitet, aber aus)
- Start, Stopp, Neustart, Live-Protokoll und automatischer Neustart nach Fehlern
- Oberfläche auf Deutsch und Englisch (Knopf oben rechts; Standard nach Browsersprache)

## Anleitung

Nebula ist als Go-Bibliothek in das Programm `nebula-webui` eingebaut und läuft mit einem eigenen Netzwerk-Stack (gVisor) statt einer
virtuellen Netzwerkkarte. Daraus folgt:

| geht | geht nicht |
|---|---|
| Andere Geräte erreichen weitergeleitete TCP-Dienste des NAS über dessen Nebula-IP | Das NAS selbst baut keine Verbindungen zu anderen Nebula-Geräten auf (z. B. Hyper Backup über Nebula) |
| Ping auf die Nebula-IP des NAS | UDP-Dienste unter der Nebula-IP des NAS |
| Lighthouse, Relay und NAT-Durchdringung wie gewohnt | Ping auf Geräte im LAN hinter dem NAS |
| Zugriff ins LAN hinter dem NAS (TCP und UDP, siehe unten) | `tun.unsafe_routes` in der Config des NAS selbst |

Die Nebula-Firewall (`firewall.inbound` in der config.yml) muss die weitergeleiteten Ports zulassen. Weitergeleitete Verbindungen
kommen bei DSM von 127.0.0.1 an.

### Zugriff ins NAS-Netz (Subnetz-Routing)

Andere Nebula-Geräte können über das NAS Geräte im LAN des NAS erreichen, z. B. `192.168.1.0/24`. Dafür:

1. **Zertifikat des NAS** mit dem LAN als „unsafe network“ ausstellen:
   `nebula-cert sign -name synology -networks 10.42.0.10/24 -unsafe-networks 192.168.1.0/24`
2. **Firewall des NAS:** Eine Regel in `firewall.inbound` braucht `local_cidr` mit dem LAN, z. B.
   `- { port: any, proto: any, group: laptops, local_cidr: 192.168.1.0/24 }`
3. **Config der anderen Geräte:** unter `tun.unsafe_routes` das LAN über die Nebula-IP des NAS leiten:
   `- { route: 192.168.1.0/24, via: 10.42.0.10 }`

Das NAS nimmt TCP- und UDP-Verbindungen an diese Adressen an und baut sie selbst zum Ziel im LAN auf. Im LAN kommen sie
deshalb von der LAN-IP des NAS; im Router ist keine Rückroute nötig. Ping (ICMP) ins LAN geht nicht. Die Oberfläche zeigt
die gerouteten Netze im Feld „Dieser Knoten“.

## Erstellen

Voraussetzungen: Python 3.8+ und Go (Version laut `webui/go.mod`). Beim ersten Bauen lädt Go die Abhängigkeiten.

```powershell
python build.py                # alle Architekturen
python build.py --arch amd64   # nur x86_64
python build.py --rev 8        # Revision erhöhen, damit DSM das Paket als Update annimmt
```

Ergebnis: `dist/nebula-<arch>-<nebula-version>-<rev>.spk`

| `--arch` | Synology-CPU |
|---|---|
| `amd64` | Intel/AMD (x86_64), die meisten Plus-Modelle |
| `arm64` | Realtek RTD1296/1619B, Armada 37xx (z. B. DS220j, DS223) |
| `armv7` | Annapurna Alpine, Armada 38x |
| `386`   | ältere 32-Bit-Intel (evansport) |

## Installieren

Fertige Pakete gibt es auf GitHub unter **Releases**; alternativ selbst bauen (siehe oben).

1. Paket-Zentrum → **Manuelle Installation** → passende `.spk` wählen und den Hinweis zu Drittanbietern bestätigen.
2. `http://<NAS-IP>:4243` öffnen (oder „Öffnen“ im Paket-Zentrum) und die config.yml installieren.
3. Im Router UDP **4242** (bzw. `listen.port`) an das NAS weiterleiten, wenn es direkt erreichbar sein soll.
4. Bei Bedarf die Port-Weiterleitungen anpassen. Danach ist z. B. DSM unter `https://<Nebula-IP>:5001` erreichbar.

Wer von einer älteren Version mit Einrichtungsskript kommt, kann die Aufgabe im Aufgabenplaner löschen.

## Daten

`/var/packages/nebula/var/`: `config/config.yml` (vorherige Version: `config.yml.bak`), `pki/`, `forwards.json`, `nebula.log`, `webui.log`.

## Entwicklung

```powershell
cd webui
go test ./...                                         # inkl. Ende-zu-Ende-Test mit zwei Nebula-Knoten
$env:NEBULA_UI_ADDR="127.0.0.1:4243"; go test -run TestEndToEnd -timeout 15m .   # Oberfläche mit echten Daten ansehen
```

## Lizenz

MIT, siehe [LICENSE](LICENSE). `webui/nebsvc` ist eine angepasste Kopie von `github.com/slackhq/nebula/service`
(MIT-Lizenz, siehe `webui/nebsvc/LICENSE-nebula`), erweitert um ICMP-Ping. Nebula ist ein Projekt von Slack/Defined Networking;
dieses Paket ist kein offizielles Produkt von Nebula oder Synology.

@Made With Claude
