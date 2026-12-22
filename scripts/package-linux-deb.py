#!/usr/bin/env python3
"""Build a self-contained Debian/Ubuntu .deb desktop package for Water on any host."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import struct
import tarfile
import tempfile
import time

from package_linux_portable_lib import collect_runtime_libraries, unpack_runtime_packages


def relocate_interpreter(path: Path, loader: str) -> None:
    """Point ELF64 PT_INTERP to the installed bundled musl loader."""
    interpreter = loader.encode("ascii") + b"\x00"
    if len(interpreter) > 4096:
        raise ValueError("loader path exceeds Linux interpreter limit")
    with path.open("r+b") as f:
        header = f.read(64)
        if len(header) != 64 or header[:6] != b"\x7fELF\x02\x01":
            raise ValueError(f"expected little-endian ELF64: {path}")
        phoff = struct.unpack_from("<Q", header, 32)[0]
        phentsize = struct.unpack_from("<H", header, 54)[0]
        phnum = struct.unpack_from("<H", header, 56)[0]
        if phentsize != 56:
            raise ValueError(f"unexpected ELF64 program header size: {phentsize}")
        for idx in range(phnum):
            entry_off = phoff + idx * phentsize
            f.seek(entry_off)
            prog = bytearray(f.read(phentsize))
            p_type = struct.unpack_from("<I", prog, 0)[0]
            if p_type == 3:  # PT_INTERP
                f.seek(0, os.SEEK_END)
                new_off = f.tell()
                f.write(interpreter)
                struct.pack_into("<Q", prog, 8, new_off)
                struct.pack_into("<Q", prog, 32, len(interpreter))
                struct.pack_into("<Q", prog, 40, len(interpreter))
                f.seek(entry_off)
                f.write(prog)
                return
    raise ValueError(f"missing PT_INTERP in {path}")


def write_ar_member(out: io.BufferedIOBase, name: str, data: bytes, mtime: int) -> None:
    header = (
        f"{name:<16}"
        f"{mtime:<12d}"
        f"{0:<6d}"
        f"{0:<6d}"
        f"{0o100644:<8o}"
        f"{len(data):<10d}"
        "`\n"
    ).encode("ascii")
    if len(header) != 60:
        raise ValueError(f"invalid ar header length for {name}: {len(header)}")
    out.write(header)
    out.write(data)
    if len(data) % 2 == 1:
        out.write(b"\n")


def add_bytes_to_tar(tar: tarfile.TarFile, arcname: str, data: bytes, mode: int, mtime: int) -> None:
    info = tarfile.TarInfo(name=arcname)
    info.size = len(data)
    info.mode = mode
    info.uid = 0
    info.gid = 0
    info.uname = "root"
    info.gname = "root"
    info.mtime = mtime
    tar.addfile(info, io.BytesIO(data))


def add_dir_to_tar(tar: tarfile.TarFile, arcname: str, mtime: int) -> None:
    info = tarfile.TarInfo(name=arcname)
    info.type = tarfile.DIRTYPE
    info.mode = 0o755
    info.uid = 0
    info.gid = 0
    info.uname = "root"
    info.gname = "root"
    info.mtime = mtime
    tar.addfile(info)


def add_symlink_to_tar(tar: tarfile.TarFile, arcname: str, target: str, mtime: int) -> None:
    info = tarfile.TarInfo(name=arcname)
    info.type = tarfile.SYMTYPE
    info.linkname = target
    info.mode = 0o777
    info.uid = 0
    info.gid = 0
    info.uname = "root"
    info.gname = "root"
    info.mtime = mtime
    tar.addfile(info)


def ensure_parent_dirs(tar: tarfile.TarFile, seen_dirs: set[str], arcname: str, mtime: int) -> None:
    parts = arcname.strip("/").split("/")[:-1]
    cur = "."
    for part in parts:
        if part == ".":
            continue
        cur = f"{cur}/{part}"
        if cur not in seen_dirs:
            seen_dirs.add(cur)
            add_dir_to_tar(tar, cur + "/", mtime)


def resize_png_256(src_png: Path) -> bytes:
    try:
        from PIL import Image  # type: ignore

        with Image.open(src_png) as img:
            resized = img.convert("RGBA").resize((256, 256), Image.Resampling.LANCZOS)
            buf = io.BytesIO()
            resized.save(buf, format="PNG")
            return buf.getvalue()
    except Exception:
        return src_png.read_bytes()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", required=True, choices=("x86_64", "aarch64"))
    parser.add_argument("--variant", required=True, choices=("release", "dev"))
    parser.add_argument("--version", required=True)
    parser.add_argument("--package-dir", required=True, type=Path)
    parser.add_argument("--downloads", required=True, type=Path)
    parser.add_argument("--assets-dir", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()

    deb_arch = "amd64" if args.arch == "x86_64" else "arm64"
    pkg_name = "water" if args.variant == "release" else "water-dev"
    app_title = "Water" if args.variant == "release" else "Water Dev"
    binary_name = pkg_name
    loader_name = f"ld-musl-{args.arch}.so.1"
    install_lib_dir = f"/usr/lib/{pkg_name}"
    loader_path = f"{install_lib_dir}/lib/{loader_name}"
    mtime = int(time.time())

    manifest = json.loads(Path(__file__).with_name("linux-musl-runtime-packages.json").read_text())
    runtime_packages = manifest[args.arch]

    with tempfile.TemporaryDirectory(dir=args.output.parent) as temp:
        work = Path(temp)
        runtime_root = work / "runtime"
        runtime_root.mkdir()
        unpack_runtime_packages(runtime_packages, args.downloads, runtime_root)
        libraries = collect_runtime_libraries(runtime_root, args.arch)

        patched_bin = work / binary_name
        shutil.copy2(args.package_dir / binary_name, patched_bin)
        relocate_interpreter(patched_bin, loader_path)

        data_buf = io.BytesIO()
        md5_lines: list[str] = []
        installed_bytes = 0
        seen_dirs: set[str] = {"."}

        def add_file(rel_path: str, raw: bytes, mode: int) -> None:
            nonlocal installed_bytes
            arcname = f"./{rel_path.lstrip('/')}"
            ensure_parent_dirs(data_tar, seen_dirs, arcname, mtime)
            add_bytes_to_tar(data_tar, arcname, raw, mode, mtime)
            md5 = hashlib.md5(raw).hexdigest()
            md5_lines.append(f"{md5}  {rel_path.lstrip('/')}\n")
            installed_bytes += len(raw)

        with tarfile.open(fileobj=data_buf, mode="w:gz", format=tarfile.GNU_FORMAT) as data_tar:
            add_dir_to_tar(data_tar, "./", mtime)

            # Main merged binary + .portable marker for LIBGL_DRIVERS_PATH
            add_file(f"usr/lib/{pkg_name}/{binary_name}", patched_bin.read_bytes(), 0o755)
            add_file(f"usr/lib/{pkg_name}/.portable", b"", 0o644)

            # Bundled dynamic musl, X11, and Mesa libraries
            for name, lib_path in sorted(libraries.items()):
                mode = 0o755 if name == loader_name else 0o644
                add_file(f"usr/lib/{pkg_name}/lib/{name}", lib_path.read_bytes(), mode)
            dri_path = runtime_root / "usr/lib/dri/swrast_dri.so"
            add_file(f"usr/lib/{pkg_name}/lib/dri/swrast_dri.so", dri_path.read_bytes(), 0o644)

            # /usr/bin/<pkg_name> symlink -> /usr/lib/<pkg_name>/<pkg_name>
            ensure_parent_dirs(data_tar, seen_dirs, f"./usr/bin/{binary_name}", mtime)
            add_symlink_to_tar(data_tar, f"./usr/bin/{binary_name}", f"/usr/lib/{pkg_name}/{binary_name}", mtime)

            # Desktop entry registering Water as a terminal emulator
            desktop_entry = (
                "[Desktop Entry]\n"
                "Version=1.0\n"
                "Type=Application\n"
                f"Name={app_title}\n"
                "GenericName=Terminal\n"
                "Comment=Fast, cross-platform terminal emulator\n"
                f"Exec=/usr/bin/{binary_name}\n"
                f"Icon={pkg_name}\n"
                "Terminal=false\n"
                "Categories=System;TerminalEmulator;\n"
                "Keywords=shell;prompt;command;commandline;\n"
                "StartupNotify=true\n"
                f"StartupWMClass={pkg_name}\n"
            ).encode("utf-8")
            add_file(f"usr/share/applications/{pkg_name}.desktop", desktop_entry, 0o644)

            # Application icons (SVG + 256x256 PNG)
            svg_icon = args.assets_dir / "Water.svg"
            png_icon = args.assets_dir / "Water.png"
            if svg_icon.is_file():
                add_file(f"usr/share/icons/hicolor/scalable/apps/{pkg_name}.svg", svg_icon.read_bytes(), 0o644)
            if png_icon.is_file():
                add_file(f"usr/share/icons/hicolor/256x256/apps/{pkg_name}.png", resize_png_256(png_icon), 0o644)

            # Licenses & copyright
            licenses_dir = args.package_dir / "Licenses"
            if licenses_dir.is_dir():
                for lic_file in sorted(licenses_dir.rglob("*")):
                    if lic_file.is_file():
                        rel = lic_file.relative_to(licenses_dir).as_posix()
                        add_file(f"usr/share/doc/{pkg_name}/Licenses/{rel}", lic_file.read_bytes(), 0o644)
            runtime_manifest_bytes = (json.dumps(runtime_packages, indent=2) + "\n").encode("utf-8")
            add_file(
                f"usr/share/doc/{pkg_name}/Licenses/linux-musl/runtime-packages.json",
                runtime_manifest_bytes,
                0o644,
            )
            copyright_text = (
                f"{app_title} {args.version}\n"
                f"Third-party and runtime licenses are installed under /usr/share/doc/{pkg_name}/Licenses/.\n"
            ).encode("utf-8")
            add_file(f"usr/share/doc/{pkg_name}/copyright", copyright_text, 0o644)

            # Bundled Agent skills
            skills_dir = args.package_dir / "skills"
            if not (skills_dir / "water-control" / "SKILL.md").is_file():
                raise ValueError(f"missing required bundled skill in {skills_dir}")
            for skill_file in sorted(skills_dir.rglob("*")):
                if skill_file.is_file():
                    rel = skill_file.relative_to(skills_dir).as_posix()
                    add_file(f"usr/share/{pkg_name}/skills/{rel}", skill_file.read_bytes(), 0o644)

        data_tar_bytes = data_buf.getvalue()
        installed_kb = max(1, (installed_bytes + 1023) // 1024)

        control_text = (
            f"Package: {pkg_name}\n"
            f"Version: {args.version}\n"
            "Section: x11\n"
            "Priority: optional\n"
            f"Architecture: {deb_arch}\n"
            f"Installed-Size: {installed_kb}\n"
            "Provides: x-terminal-emulator\n"
            "Maintainer: SurTeam <noreply@surteam.dev>\n"
            "Homepage: https://github.com/SurTeam/Water\n"
            f"Description: {app_title} terminal emulator\n"
            " Fast, cross-platform terminal emulator with workspace management,\n"
            " remote SSH server attachment, and Agent status integration.\n"
        ).encode("utf-8")

        postinst = (
            "#!/bin/sh\n"
            "set -e\n"
            'if [ "$1" = "configure" ]; then\n'
            "  if command -v update-alternatives >/dev/null 2>&1; then\n"
            f"    update-alternatives --install /usr/bin/x-terminal-emulator x-terminal-emulator /usr/bin/{binary_name} 40\n"
            "  fi\n"
            "  if command -v update-desktop-database >/dev/null 2>&1; then\n"
            "    update-desktop-database -q /usr/share/applications || true\n"
            "  fi\n"
            "  if command -v gtk-update-icon-cache >/dev/null 2>&1; then\n"
            "    gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor || true\n"
            "  fi\n"
            "fi\n"
        ).encode("utf-8")

        prerm = (
            "#!/bin/sh\n"
            "set -e\n"
            'if [ "$1" = "remove" ] || [ "$1" = "deconfigure" ]; then\n'
            "  if command -v update-alternatives >/dev/null 2>&1; then\n"
            f"    update-alternatives --remove x-terminal-emulator /usr/bin/{binary_name} || true\n"
            "  fi\n"
            "fi\n"
        ).encode("utf-8")

        control_buf = io.BytesIO()
        with tarfile.open(fileobj=control_buf, mode="w:gz", format=tarfile.GNU_FORMAT) as ctrl_tar:
            add_dir_to_tar(ctrl_tar, "./", mtime)
            add_bytes_to_tar(ctrl_tar, "./control", control_text, 0o644, mtime)
            add_bytes_to_tar(ctrl_tar, "./md5sums", "".join(md5_lines).encode("utf-8"), 0o644, mtime)
            add_bytes_to_tar(ctrl_tar, "./postinst", postinst, 0o755, mtime)
            add_bytes_to_tar(ctrl_tar, "./prerm", prerm, 0o755, mtime)
        control_tar_bytes = control_buf.getvalue()

        tmp_deb = work / args.output.name
        with tmp_deb.open("wb") as out:
            out.write(b"!<arch>\n")
            write_ar_member(out, "debian-binary", b"2.0\n", mtime)
            write_ar_member(out, "control.tar.gz", control_tar_bytes, mtime)
            write_ar_member(out, "data.tar.gz", data_tar_bytes, mtime)
        tmp_deb.replace(args.output)


if __name__ == "__main__":
    main()
