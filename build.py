#!/usr/bin/env python3
"""Baut Synology-Pakete (.spk) für Nebula (DSM 7.2+), die als Paket-Benutzer laufen.

Nebula ist als Go-Bibliothek in das Programm nebula-webui eingebaut (Version laut webui/go.mod).
Voraussetzungen: Python 3.8+, Go (Version laut webui/go.mod).

Beispiele:
    python build.py               # alle Architekturen
    python build.py --arch amd64  # nur x86_64
    python build.py --rev 5       # Paket-Revision setzen (muss für Updates steigen)
"""

import argparse
import gzip
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile
import time

ROOT = os.path.dirname(os.path.abspath(__file__))
SPK = os.path.join(ROOT, "spk")
WEBUI = os.path.join(ROOT, "webui")
ICONS = os.path.join(ROOT, "icons")
DIST = os.path.join(ROOT, "dist")
CACHE = os.path.join(ROOT, ".cache")

# Name -> (GOARCH, GOARM, DSM-arch-Liste)
ARCHS = {
    "amd64": ("amd64", "", "x86_64"),
    "arm64": ("arm64", "", "armv8 aarch64 rtd1296 rtd1619b armada37xx"),
    "armv7": ("arm", "7", "armv7 alpine alpine4k armada370 armada375 armada38x armadaxp comcerto2k monaco"),
    "386":   ("386", "", "i686 evansport"),
}

SCRIPTS = ["start-stop-status", "preinst", "postinst", "preuninst", "postuninst", "preupgrade", "postupgrade"]


def log(msg):
    print(msg, flush=True)


def nebula_version():
    out = subprocess.check_output(["go", "list", "-m", "-f", "{{.Version}}", "github.com/slackhq/nebula"], cwd=WEBUI)
    return out.decode().strip().lstrip("v")


def build_webui(goarch, goarm):
    env = dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0")
    if goarm:
        env["GOARM"] = goarm
    os.makedirs(CACHE, exist_ok=True)
    out = os.path.join(CACHE, "nebula-webui-%s%s" % (goarch, goarm))
    subprocess.check_call(["go", "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "."], cwd=WEBUI, env=env)
    with open(out, "rb") as f:
        return f.read()


def read_text_lf(path):
    with open(path, "rb") as f:
        return f.read().replace(b"\r\n", b"\n")


def add_bytes(tf, name, data, mode=0o644):
    ti = tarfile.TarInfo(name)
    ti.size = len(data)
    ti.mode = mode
    ti.mtime = int(time.time())
    ti.uname = ti.gname = "root"
    tf.addfile(ti, io.BytesIO(data))


def add_dir(tf, name):
    ti = tarfile.TarInfo(name)
    ti.type = tarfile.DIRTYPE
    ti.mode = 0o755
    ti.mtime = int(time.time())
    ti.uname = ti.gname = "root"
    tf.addfile(ti)


def build_package_tgz(webui_bin):
    pkg = os.path.join(SPK, "package")
    buf = io.BytesIO()
    with gzip.GzipFile(fileobj=buf, mode="wb", mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.GNU_FORMAT) as tf:
            for d in ("bin", "app", "ui", "ui/images"):
                add_dir(tf, d)
            add_bytes(tf, "bin/nebula-webui", webui_bin, 0o755)
            add_bytes(tf, "app/nebula.sc", read_text_lf(os.path.join(pkg, "app", "nebula.sc")))
            add_bytes(tf, "ui/config", read_text_lf(os.path.join(pkg, "ui", "config")))
            for img in sorted(os.listdir(os.path.join(pkg, "ui", "images"))):
                with open(os.path.join(pkg, "ui", "images", img), "rb") as f:
                    add_bytes(tf, "ui/images/" + img, f.read())
    return buf.getvalue()


def build_spk(arch, version):
    goarch, goarm, dsm_arch = ARCHS[arch]
    log("[%s] baue nebula-webui mit eingebautem Nebula (GOARCH=%s%s)" % (arch, goarch, " GOARM=" + goarm if goarm else ""))
    package_tgz = build_package_tgz(build_webui(goarch, goarm))

    info = read_text_lf(os.path.join(SPK, "INFO.in")).decode("utf-8")
    info = (info.replace("@VERSION@", version)
                .replace("@ARCH@", dsm_arch)
                .replace("@CREATE_TIME@", time.strftime("%Y%m%d-%H:%M:%S")))
    info += 'checksum="%s"\n' % hashlib.md5(package_tgz).hexdigest()

    os.makedirs(DIST, exist_ok=True)
    out = os.path.join(DIST, "nebula-%s-%s.spk" % (arch, version))
    with tarfile.open(out, "w", format=tarfile.GNU_FORMAT) as tf:
        add_bytes(tf, "INFO", info.encode("utf-8"))
        add_bytes(tf, "package.tgz", package_tgz)
        add_dir(tf, "scripts")
        for s in SCRIPTS:
            p = os.path.join(SPK, "scripts", s)
            data = read_text_lf(p) if os.path.exists(p) else b"#!/bin/sh\nexit 0\n"
            add_bytes(tf, "scripts/" + s, data, 0o755)
        add_dir(tf, "conf")
        add_bytes(tf, "conf/privilege", read_text_lf(os.path.join(SPK, "conf", "privilege")))
        add_bytes(tf, "conf/resource", read_text_lf(os.path.join(SPK, "conf", "resource")))
        for icon in ("PACKAGE_ICON.PNG", "PACKAGE_ICON_256.PNG"):
            with open(os.path.join(ICONS, icon), "rb") as f:
                add_bytes(tf, icon, f.read())
    log("[%s] fertig: %s (%.1f MB)" % (arch, os.path.relpath(out, ROOT), os.path.getsize(out) / 1e6))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--arch", choices=sorted(ARCHS) + ["all"], default="all")
    ap.add_argument("--rev", type=int, default=8, help="Paket-Revision (Standard 8)")
    args = ap.parse_args()

    if shutil.which("go") is None:
        sys.exit("Go wird benötigt (https://go.dev/dl/)")
    version = "%s-%d" % (nebula_version(), args.rev)
    log("Paketversion: %s" % version)
    for a in (sorted(ARCHS) if args.arch == "all" else [args.arch]):
        build_spk(a, version)


if __name__ == "__main__":
    main()
