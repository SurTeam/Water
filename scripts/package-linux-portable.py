#!/usr/bin/env python3
"""Append the pinned musl graphics runtime and Water package to a Linux launcher."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import tarfile
import tempfile
import urllib.request
import zipfile


def unpack(package, downloads, root):
    url = package["url"]
    archive = downloads / url.rsplit("/", 1)[1]
    if not archive.exists():
        with tempfile.NamedTemporaryFile(dir=downloads) as temporary:
            print(f"Downloading {url}", flush=True)
            with urllib.request.urlopen(url, timeout=120) as response:
                shutil.copyfileobj(response, temporary)
            temporary.flush()
            with open(temporary.name, "rb") as source:
                if hashlib.file_digest(source, "sha256").hexdigest() != package["sha256"]:
                    raise ValueError(f"SHA256 mismatch: {url}")
            shutil.copyfile(temporary.name, archive)
    with archive.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != package["sha256"]:
            raise ValueError(f"SHA256 mismatch: {archive}")
    with tarfile.open(archive, ignore_zeros=True) as bundle:
        def library(member, destination):
            member.name = member.name.removeprefix("./")
            if not member.name.startswith(("usr/lib/", "lib/")):
                return None
            if member.issym() and member.linkname.startswith("/"):
                member.linkname = os.path.relpath(
                    root / member.linkname.lstrip("/"), root / Path(member.name).parent
                )
            return tarfile.data_filter(member, destination)
        bundle.extractall(root, filter=library)


def write_payload(archive, package_dir, root, packages, arch):
    skill_file = package_dir / "skills" / "water-control" / "SKILL.md"
    if not skill_file.is_file():
        raise ValueError(f"missing required bundled skill: {skill_file}")
    with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as bundle:
        for path in sorted(package_dir.rglob("*")):
            if path.is_file():
                bundle.write(path, path.relative_to(package_dir).as_posix())
        libraries = {}
        for parent in (root / "lib", root / "usr/lib"):
            for path in sorted(parent.glob("*.so*")):
                if path.is_file() and (".so." in path.name or path.name.startswith(("libgallium-", "libSPIRV-Tools.so"))):
                    libraries[path.name] = path
        required = (f"ld-musl-{arch}.so.1", "libX11.so.6", "libEGL.so.1", "libGL.so.1", "libGLESv2.so.2")
        for name in required:
            if name not in libraries:
                raise ValueError(f"missing runtime library {name}")
        for name, path in libraries.items():
            bundle.write(path, f"lib/{name}")
        bundle.write(root / "usr/lib/dri/swrast_dri.so", "lib/dri/swrast_dri.so")
        bundle.writestr("Licenses/linux-musl/runtime-packages.json", json.dumps(packages, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("arch", choices=("x86_64", "aarch64"))
    parser.add_argument("launcher", type=Path)
    parser.add_argument("package", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("downloads", type=Path)
    args = parser.parse_args()
    packages = json.loads(Path(__file__).with_name("linux-musl-runtime-packages.json").read_text())[args.arch]
    args.downloads.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.output.parent) as temp:
        work = Path(temp)
        root = work / "root"
        root.mkdir()
        for package in packages:
            unpack(package, args.downloads, root)
        payload = work / "payload.zip"
        write_payload(payload, args.package, root, packages, args.arch)
        with payload.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        with zipfile.ZipFile(payload, "a") as bundle:
            bundle.comment = digest.encode("ascii")
        executable = work / "water"
        with executable.open("wb") as target:
            for source in (args.launcher, payload):
                with source.open("rb") as stream:
                    shutil.copyfileobj(stream, target)
        executable.chmod(0o755)
        executable.replace(args.output)


if __name__ == "__main__":
    main()
