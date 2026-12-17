# Anleitung: Projekt auf GitHub veröffentlichen

Diese Anleitung beschreibt, wie das Projekt als GitHub-Repository angelegt wird, wie die Pakete dort automatisch
gebaut werden und wie ein neues Release entsteht.

## Was im Repository liegt

| Datei / Ordner | Zweck |
|---|---|
| `README.md`, `README.en.md` | Beschreibung auf Deutsch und Englisch (GitHub zeigt `README.md` auf der Startseite) |
| `LICENSE` | MIT-Lizenz für den eigenen Code |
| `webui/nebsvc/LICENSE-nebula` | MIT-Lizenz von Nebula für den kopierten Teil `nebsvc` |
| `.gitignore` | hält Build-Ergebnisse (`dist/`, `.cache/`, `*.spk`) aus dem Repository heraus |
| `.gitattributes` | erzwingt LF-Zeilenenden, damit die Shell-Skripte auf dem NAS laufen |
| `.github/workflows/build.yml` | GitHub Actions: Tests, Paketbau und Releases |
| `.github/release-notes/` | Beschreibungstexte für die Releases (eine Datei pro Tag) |
| `docs/screenshot-de.png`, `docs/screenshot-en.png` | Screenshots der Weboberfläche für die beiden READMEs |
| `build.py`, `spk/`, `webui/`, `icons/` | Quellcode und Paketdateien |

Die fertigen `.spk`-Dateien gehören **nicht** in den Quellcode des Repositorys, sondern als Download in ein **Release**
(siehe Abschnitt 5). Deshalb schließt `.gitignore` den Ordner `dist/` aus. Beim Kopieren aus Dropbox (Abschnitt 3) bleibt
`dist/` im Dropbox-Ordner; von dort werden die Pakete für das erste Release hochgeladen.

## 1. Git installieren

Git ist auf diesem Rechner noch nicht installiert. In PowerShell:

```powershell
winget install --id Git.Git -e
```

Danach PowerShell neu öffnen und einmalig Name und E-Mail für Commits festlegen:

```powershell
git config --global user.name "Dein Name"
```

```powershell
git config --global user.email "deine-adresse@example.com"
```

Tipp: GitHub bietet unter *Settings → Emails* eine `…@users.noreply.github.com`-Adresse an, wenn die eigene Adresse
nicht in den Commits stehen soll.

Wer lieber mit Maus arbeitet, kann statt der Befehle unten auch **GitHub Desktop** nutzen (`winget install --id GitHub.GitHubDesktop -e`):
*File → Add local repository* auf den Projektordner, dann *Publish repository*.

## 2. Leeres Repository auf GitHub anlegen

1. Auf <https://github.com/new> gehen.
2. Name z. B. `nebula-synology`, Sichtbarkeit nach Wunsch (öffentlich oder privat).
3. **Keine** README, keine `.gitignore` und keine Lizenz anlegen lassen – das alles ist schon im Projekt.
4. *Create repository* klicken und die angezeigte Adresse kopieren, z. B. `https://github.com/<benutzer>/nebula-synology.git`.

Vorschlag für die Beschreibung: *Nebula VPN als Synology-Paket für DSM 7.2+ mit Weboberfläche*.
Passende Topics: `nebula`, `synology`, `dsm`, `spk`, `vpn`, `overlay-network`.

## 3. Projekt hochladen

Achtung Dropbox: Der Projektordner liegt in Dropbox. Ein `.git`-Ordner in Dropbox kann bei gleichzeitiger Nutzung auf
mehreren Rechnern Konfliktkopien erzeugen und das Repository beschädigen. Am sichersten ist es, das Repository
außerhalb von Dropbox zu führen, z. B. in `C:\Projekte\nebula-synology`, und den Ordner dorthin zu kopieren:

```powershell
robocopy "E:\Dropbox\Weltenstein Dropbox\Claude\Nebula Synology\nebula-synology" "C:\Projekte\nebula-synology" /E /XD dist .cache
```

Dann im Projektordner:

```powershell
cd C:\Projekte\nebula-synology
```

```powershell
git init -b main
```

```powershell
git add .
```

Vor dem ersten Commit prüfen, dass nur Quellcode dabei ist (keine `.spk`, kein `dist/`, keine Schlüssel oder `config.yml`):

```powershell
git status
```

```powershell
git commit -m "Nebula für Synology: erste Version"
```

```powershell
git remote add origin https://github.com/<benutzer>/nebula-synology.git
```

```powershell
git push -u origin main
```

Beim ersten `git push` öffnet sich ein Browserfenster zur Anmeldung bei GitHub.

## 4. Automatischen Build prüfen

Nach dem Push startet unter dem Reiter **Actions** der Workflow *Build*. Er

1. führt `go vet` und alle Tests aus (inklusive Ende-zu-Ende-Test mit zwei Nebula-Knoten),
2. baut die Pakete für alle vier Architekturen,
3. legt sie als Artefakt `spk-pakete` am Lauf ab (Download unten auf der Seite des Laufs).

Diese Entwicklungs-Builds haben die Revision 0 (z. B. `1.12.0-0`) und sind nur zum Testen gedacht. DSM nimmt sie nicht
als Update über eine installierte Release-Version an.

## 5. Erstes Release mit den fertigen SPK-Dateien

Die vier Pakete der aktuellen Version liegen bereits gebaut im Ordner `dist/`:

| Datei | Für NAS mit |
|---|---|
| `nebula-amd64-1.12.0-7.spk` | Intel- oder AMD-Prozessor (64 Bit) |
| `nebula-arm64-1.12.0-7.spk` | 64-Bit-ARM-Prozessor |
| `nebula-armv7-1.12.0-7.spk` | 32-Bit-ARM-Prozessor |
| `nebula-386-1.12.0-7.spk` | ältere 32-Bit-Intel-Modelle |
| `SHA256SUMS.txt` | Prüfsummen der vier Pakete |

Der Text für das Release steht fertig in [`.github/release-notes/v1.12.0-7.md`](.github/release-notes/v1.12.0-7.md).

Das Release lässt sich direkt im Browser anlegen:

1. Im Repository rechts auf **Releases** → **Draft a new release** (bzw. *Create a new release*).
2. **Choose a tag** → `v1.12.0-7` eintippen → *Create new tag: v1.12.0-7 on publish*. Ziel-Branch: `main`.
3. Titel: `Nebula für Synology v1.12.0-7`.
4. In das Beschreibungsfeld den Inhalt von `.github/release-notes/v1.12.0-7.md` kopieren.
5. Die vier `.spk`-Dateien und `SHA256SUMS.txt` aus `dist/` in das Feld *Attach binaries* ziehen und warten, bis alle hochgeladen sind.
6. **Publish release** klicken.

Beim Veröffentlichen legt GitHub das Tag an. Das startet auch den Workflow: Er baut die Pakete auf GitHub neu und ersetzt
die hochgeladenen Dateien durch diese Builds (gleicher Name, gleiche Version). Schlägt der Workflow fehl, bleiben die von
Hand hochgeladenen Dateien im Release.

Alternativ mit der GitHub-Kommandozeile (`winget install --id GitHub.cli -e`, danach `gh auth login`), im Projektordner:

```powershell
gh release create v1.12.0-7 dist\nebula-386-1.12.0-7.spk dist\nebula-amd64-1.12.0-7.spk dist\nebula-arm64-1.12.0-7.spk dist\nebula-armv7-1.12.0-7.spk dist\SHA256SUMS.txt --title "Nebula für Synology v1.12.0-7" --notes-file .github\release-notes\v1.12.0-7.md --target main
```

Prüfsumme einer heruntergeladenen Datei unter Windows kontrollieren:

```powershell
Get-FileHash .\nebula-amd64-1.12.0-7.spk -Algorithm SHA256
```

## 6. Weitere Releases

Jedes weitere Release entsteht durch ein Git-Tag der Form `v<Nebula-Version>-<Revision>`:

```powershell
git tag v1.12.0-8
```

```powershell
git push origin v1.12.0-8
```

Der Workflow prüft, ob die Nebula-Version im Tag zu `webui/go.mod` passt, baut die Pakete mit dieser Revision und legt
unter **Releases** ein Release mit allen vier `.spk`-Dateien und `SHA256SUMS.txt` an. Als Beschreibung nimmt er
`.github/release-notes/<Tag>.md`, falls vorhanden (also z. B. `v1.12.0-8.md` vorher anlegen und committen), sonst
automatisch erzeugte Änderungsnotizen.

Wer lokal baut, muss die Revision passend angeben, z. B. `python build.py --rev 8`.

Wichtig: Für jedes neue Release muss die Revision steigen (`-8`, `-9`, …), sonst bietet DSM das Paket nicht als Update an.

## 7. Änderungen und neue Nebula-Versionen

Normale Änderungen:

```powershell
git add .
```

```powershell
git commit -m "Kurze Beschreibung der Änderung"
```

```powershell
git push
```

Neue Nebula-Version einbinden (Beispiel 1.13.0):

```powershell
cd webui
go get github.com/slackhq/nebula@v1.13.0
go mod tidy
go test ./...
```

Weil `webui/nebsvc` eine angepasste Kopie von `nebula/service` ist, sollte man bei einem Nebula-Update prüfen, ob sich
`service/service.go` oder `service/listener.go` im Nebula-Projekt geändert hat, und die Änderungen übernehmen.
Danach committen, pushen und ein Tag wie `v1.13.0-1` setzen (die Revision darf bei neuer Nebula-Version wieder bei 1 beginnen).

## Checkliste vor dem ersten Push

- [ ] `git status` zeigt keine `.spk`-Dateien und keinen `dist/`- oder `.cache/`-Ordner
- [ ] keine eigene `config.yml`, keine Zertifikate oder Schlüssel im Projektordner
- [ ] Lizenz passt (MIT; bei Bedarf in `LICENSE` den Namen eintragen)
- [ ] Adresse des Repositorys in den Befehlen oben angepasst
- [ ] nach dem Push: Release `v1.12.0-7` mit den vier `.spk`-Dateien und `SHA256SUMS.txt` angelegt (Abschnitt 5)
