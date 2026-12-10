"""Shared helpers for unpacking pinned Alpine musl graphics runtime libraries."""

import hashlib
import os
from pathlib import Path
import shutil
import tarfile
import tempfile
import urllib.request


def unpack_runtime_packages(packages: list[dict], downloads: Path, root: Path) -> None:
    downloads.mkdir(parents=True, exist_ok=True)
    for package in packages:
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


def collect_runtime_libraries(root: Path, arch: str) -> dict[str, Path]:
    libraries: dict[str, Path] = {}
    for parent in (root / "lib", root / "usr/lib"):
        for path in sorted(parent.glob("*.so*")):
            if path.is_file() and (
                ".so." in path.name or path.name.startswith(("libgallium-", "libSPIRV-Tools.so"))
            ):
                libraries[path.name] = path
    required = (f"ld-musl-{arch}.so.1", "libX11.so.6", "libEGL.so.1", "libGL.so.1", "libGLESv2.so.2")
    for name in required:
        if name not in libraries:
            raise ValueError(f"missing runtime library {name}")
    return libraries
