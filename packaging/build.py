"""Build CloudOS amd64 releases without installing or running any payload."""

import argparse
import gzip
import hashlib
import io
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

import ipxe


HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
DIST = ROOT / ".tmp" / "cluster-dist"
CORE = {"cluster": "cluster-server", "guestool": "guestool-service"}
UNITS = {"cluster-server": "cloudos-cluster-server", "guestool-service": "guestool-linux"}


def commands(product, target):
    daemon = "cluster-server" if product == "cluster" else f"guestool-{target}"
    return daemon, f"{product}ctl", f"{product}-desktop"


def compile_go(stage, product, target, version=None):
    env = dict(os.environ, GOOS=target, GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="0",
               GOWORK="off", GOTOOLCHAIN="go1.27.3", GOFLAGS="", GOENV="off", GOEXPERIMENT="")
    for name in commands(product, target):
        desktop = name.endswith("-desktop")
        source_dir = "manager" if product == "cluster" else product
        module = ROOT / source_dir / "desktop" if desktop else ROOT / source_dir
        package = "." if desktop else f"./cmd/{name}"
        output = stage / (name + (".exe" if target == "windows" else ""))
        tags = ["-tags", "mygo_nowebview"] if desktop else []
        flags = "-s -w -buildid="
        if product == 'guestool' and version:
            flags += f' -X clouddesktop/guestool/internal/inventory.Version={version}'
        if product == 'cluster' and version:
            flags += f' -X main.version={version}'
        if desktop and target == "windows":
            flags += " -H=windowsgui"
        modfile = stage / f"{name}.mod"
        shutil.copyfile(module / "go.mod", modfile)
        shutil.copyfile(module / "go.sum", modfile.with_suffix(".sum"))
        print(f"Building {target}/amd64 {name}", flush=True)
        subprocess.run(["go", "build", *tags, "-mod=readonly", f"-modfile={modfile}", "-trimpath",
                        "-buildvcs=false", f"-ldflags={flags}", "-o", output, package],
                       cwd=module, env=env, check=True)


def makensis():
    if path := os.environ.get("MAKENSIS") or shutil.which("makensis"):
        return Path(path).resolve(strict=True)
    if local := os.environ.get("LOCALAPPDATA"):
        cached = Path(local) / "electron-builder/Cache/nsis/nsis-3.0.4.1/makensis.exe"
        if cached.is_file():
            return cached
    raise SystemExit("NSIS 3 required: set MAKENSIS to the compiler executable")


def windows(compiler, stage, product, version, assets):
    output = stage / f"cloudos-{product}-{version}-windows-amd64-setup.exe"
    switch = "/" if os.name == "nt" else "-"
    options = ["V2", "NOCONFIG", f"DPRODUCT={product}", f"DVERSION={version}",
               f"DSTAGE={stage}", f"DOUTPUT={output}"]
    if product == "cluster":
        for name in ipxe.PATHS:
            path = stage / name
            path.parent.mkdir(exist_ok=True)
            path.write_bytes(assets[name])
        options.append(f"DIPXE_BASE={ipxe.BASE}")
    subprocess.run([compiler, *(switch + option for option in options), HERE / "windows.nsi"], check=True)
    return output


def tar_gz(files):
    buffer = io.BytesIO()
    with gzip.GzipFile(fileobj=buffer, mode="wb", mtime=0, compresslevel=6) as compressed:
        with tarfile.open(fileobj=compressed, mode="w|", format=tarfile.USTAR_FORMAT) as archive:
            for path, data in sorted(files.items()):
                info = tarfile.TarInfo("./" + path)
                info.mode = 0o755 if path.startswith("usr/bin/") else 0o644
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


def deb(package, version, binaries, assets):
    product, role = package.split("-", 1)
    daemon, control, desktop = commands(product, "linux")
    title = f"CloudOS {product.title()} {role.title()}"
    if role == "desktop":
        launcher = (f"[Desktop Entry]\nType=Application\nName={title}\nExec=/usr/bin/{desktop}\n"
                    "Terminal=false\nCategories=System;\n")
        files = {f"usr/bin/{desktop}": binaries[desktop],
                 f"usr/share/applications/cloudos-{desktop}.desktop": launcher.encode()}
        depends = "libgtk-3-0 | libgtk-3-0t64, libepoxy0, libgl1, libgl1-mesa-dri, fonts-noto-cjk | fonts-wqy-zenhei"
        if product == "guestool":
            depends += f", cloudos-guestool-service (= {version})"
            files["etc/xdg/autostart/cloudos-guestool.desktop"] = launcher.replace(
                "Exec=/usr/bin/guestool-desktop", "Exec=/usr/bin/guestool-desktop -tray").encode()
        elif product == "cluster":
            for name in ipxe.PATHS:
                prefix = "cloudos-cluster" if name.startswith("netboot/") else "doc/cloudos-cluster-desktop"
                files[f"usr/share/{prefix}/{name}"] = assets[name]
    else:
        unit = UNITS[package] + ".service"
        files = {f"usr/bin/{daemon}": binaries[daemon], f"usr/bin/{control}": binaries[control],
                 f"usr/lib/systemd/system/{unit}": (HERE / unit).read_text(encoding="utf-8").encode()}
        depends = "ca-certificates"
    size = sum((len(data) + 1023) // 1024 for data in files.values())
    fields = (f"Package: cloudos-{package}\nVersion: {version}\nArchitecture: amd64\n"
              "Maintainer: CloudOS Packaging <packaging@cloudos.invalid>\nSection: admin\nPriority: optional\n"
              f"Installed-Size: {size}\nDepends: {depends}\nDescription: {title}\n")
    result = bytearray(b"!<arch>\n")
    for name, data in [("debian-binary", b"2.0\n"), ("control.tar.gz", tar_gz({"control": fields.encode()})),
                       ("data.tar.gz", tar_gz(files))]:
        result.extend(f"{name:<16}{0:<12}{0:<6}{0:<6}{'100644':<8}{len(data):<10}`\n".encode())
        result.extend(data)
        if len(data) % 2:
            result.extend(b"\n")
    return bytes(result)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", default="1.0.0")
    parser.add_argument("--target", choices=("all", "linux", "windows"), default="all")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", args.version):
        parser.error("version must be MAJOR.MINOR.PATCH")
    compiler = makensis() if args.target != "linux" else None
    DIST.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=DIST) as work:
        stage = Path(work)
        outputs = []
        for product, core in CORE.items():
            assets = ipxe.payload() if product == "cluster" else {}
            if args.target != "windows":
                compile_go(stage, product, "linux", args.version)
                binaries = {name: (stage / name).read_bytes() for name in commands(product, "linux")}
                for package in (core, f"{product}-desktop"):
                    path = stage / f"cloudos-{package}_{args.version}_amd64.deb"
                    path.write_bytes(deb(package, args.version, binaries, assets))
                    outputs.append(path)
            if compiler:
                compile_go(stage, product, "windows", args.version)
                outputs.append(windows(compiler, stage, product, args.version, assets))
        sums = stage / ("SHA256SUMS" if args.target == "all" else f"SHA256SUMS.{args.target}")
        sums.write_bytes("".join(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n"
                                 for path in sorted(outputs)).encode())
        for path in [*outputs, sums]:
            print(path.replace(DIST / path.name))


if __name__ == "__main__":
    main()
