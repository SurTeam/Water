#!/usr/bin/env python3
"""Generate release-build.json and SHA256SUMS for the 14 built release assets in dist/."""

import argparse
import hashlib
import json
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
VARIANT = "release"


def expected_assets(version: str) -> list[str]:
    return sorted(
        [
            f"Water-{version}-macOS-amd64.zip",
            f"Water-{version}-macOS-arm64.zip",
            f"Water-{version}-windows-amd64-setup.exe",
            f"Water-{version}-windows-arm64-setup.exe",
            f"water-{version}-windows-amd64.exe",
            f"water-{version}-windows-amd64.zip",
            f"water-{version}-windows-arm64.exe",
            f"water-{version}-windows-arm64.zip",
            f"water-{version}-aarch64-linux",
            f"water-{version}-aarch64-linux.tar.gz",
            f"water-{version}-x86_64-linux",
            f"water-{version}-x86_64-linux.tar.gz",
            f"water_{version}_amd64.deb",
            f"water_{version}_arm64.deb",
        ]
    )


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def command_output(args: list[str], cwd: Path | None = None) -> str:
    try:
        return subprocess.check_output(args, cwd=cwd, text=True).strip()
    except (OSError, subprocess.CalledProcessError) as exc:
        raise SystemExit(f"failed to run {' '.join(args)}: {exc}") from exc


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dist-dir", type=Path, default=ROOT / "dist")
    parser.add_argument("--version", default=(ROOT / "VERSION").read_text().strip())
    parser.add_argument("--tag")
    parser.add_argument("--commit")
    parser.add_argument("--host")
    parser.add_argument("--go", dest="go_version")
    parser.add_argument("--payload-manifest", type=Path)
    args = parser.parse_args()

    version = args.version
    tag = args.tag or f"v{version}"
    host = args.host or command_output(["go", "env", "GOHOSTOS", "GOHOSTARCH"]).replace("\n", "/")
    go_version = args.go_version or command_output(["go", "version"])
    if args.commit:
        commit = args.commit
    else:
        try:
            commit = command_output(["git", "rev-parse", "--verify", f"{tag}^{{commit}}"], cwd=ROOT)
        except SystemExit as exc:
            raise SystemExit(f"cannot resolve tag {tag} to a commit; create the tag or pass --commit") from exc

    payload_manifest = args.payload_manifest
    if payload_manifest is None:
        arch = host.split("/", 1)[1]
        payload_manifest = ROOT / f"target/go-windows/{VARIANT}/{arch}/package/payload-manifest.json"
    if not payload_manifest.is_file():
        raise SystemExit(f"missing payload manifest: {payload_manifest}")
    embedded_servers = json.loads(payload_manifest.read_text())
    identity = embedded_servers.get("identity", {})
    if identity.get("variant") != VARIANT or identity.get("version") != version:
        raise SystemExit(
            f"payload manifest identity {identity.get('variant')}/{identity.get('version')} "
            f"does not match {VARIANT}/{version}: {payload_manifest}"
        )

    names = expected_assets(version)
    missing = [name for name in names if not (args.dist_dir / name).is_file()]
    if missing:
        raise SystemExit(
            f"missing {len(missing)} of 14 release assets in {args.dist_dir}:\n"
            + "\n".join(f"  {name}" for name in missing)
        )

    assets = []
    for name in names:
        path = args.dist_dir / name
        assets.append({"name": name, "size": path.stat().st_size, "sha256": sha256_file(path)})

    release_build = {
        "version": version,
        "tag": tag,
        "commit": commit,
        "variant": VARIANT,
        "host": host,
        "go": go_version,
        "embedded_servers": embedded_servers,
        "assets": assets,
    }
    release_build_bytes = (json.dumps(release_build, indent=2) + "\n").encode("utf-8")
    (args.dist_dir / "release-build.json").write_bytes(release_build_bytes)

    sums = [(asset["sha256"], asset["name"]) for asset in assets]
    sums.append((hashlib.sha256(release_build_bytes).hexdigest(), "release-build.json"))
    sums.sort(key=lambda entry: entry[1])
    (args.dist_dir / "SHA256SUMS").write_bytes("".join(f"{digest}  {name}\n" for digest, name in sums).encode("utf-8"))
    print(f"wrote {args.dist_dir / 'release-build.json'} and {args.dist_dir / 'SHA256SUMS'}")


if __name__ == "__main__":
    main()
