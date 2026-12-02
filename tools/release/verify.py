"""Verify the three GitHub release assets without a signing key."""

import base64
import hashlib
import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path
from zipfile import BadZipFile, ZipFile


ROOT = Path(__file__).resolve().parents[2]
RELEASE = ROOT / "releases"
# DER SubjectPublicKeyInfo header for a 32-byte Ed25519 public key.
ED25519_SPKI = bytes.fromhex("302a300506032b6570032100")


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def verify_signature(manifest, signature, publisher):
    key_id = signature["key_id"]
    if signature["algorithm"] != "ed25519" or not re.fullmatch(r"iqguard-[a-f0-9]{12}", key_id):
        raise ValueError("invalid Ed25519 signature metadata")
    keys = re.findall(rf'^\s+{key_id}:\s*"([A-Za-z0-9+/=]+)"[ \t]*$', publisher, re.MULTILINE)
    if len(keys) != 1:
        raise ValueError("publisher key not found in the public trust configuration")
    public_key = base64.b64decode(keys[0], validate=True)
    if len(public_key) != 32 or key_id != "iqguard-" + hashlib.sha256(public_key).hexdigest()[:12]:
        raise ValueError("publisher key ID does not match the public key")
    signature_bytes = base64.b64decode(signature["signature"], validate=True)
    if len(signature_bytes) != 64:
        raise ValueError("invalid Ed25519 signature length")

    with tempfile.TemporaryDirectory() as name:
        directory = Path(name)
        (directory / "manifest.json").write_bytes(manifest)
        (directory / "signature.bin").write_bytes(signature_bytes)
        (directory / "public.der").write_bytes(ED25519_SPKI + public_key)
        result = subprocess.run(
            ["openssl", "pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER",
             "-inkey", "public.der", "-sigfile", "signature.bin", "-in", "manifest.json"],
            cwd=directory, capture_output=True, timeout=10,
        )
        if result.returncode:
            raise ValueError("plugin signature verification failed")


def verify_release(tag):
    source = json.loads((ROOT / "manifest.source.json").read_text(encoding="utf-8"))
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag) or tag != "v" + source["version"]:
        raise ValueError("release tag must match the source manifest version")
    package = RELEASE / f"iq-guard-{source['version']}.s2plugin"
    publisher = RELEASE / "publisher-config.yaml"
    expected_checksums = [f"{sha256(asset)}  {asset.name}" for asset in (package, publisher)]
    checksums = (RELEASE / "CHECKSUMS.sha256").read_text(encoding="utf-8").splitlines()
    if sorted(checksums) != sorted(expected_checksums):
        raise ValueError("release files do not match CHECKSUMS.sha256")
    if publisher.read_bytes() != (ROOT / publisher.name).read_bytes():
        raise ValueError("release publisher configuration differs from the repository trust configuration")

    if package.stat().st_size > 128 * 1024 * 1024:
        raise ValueError("plugin exceeds the host upload limit")
    with ZipFile(package) as archive:
        entries = archive.infolist()
        names = {entry.filename for entry in entries}
        if len(entries) > 512 or len(names) != len(entries) or any(entry.is_dir() for entry in entries):
            raise ValueError("invalid plugin archive entries")
        if sum(entry.file_size for entry in entries) > 256 * 1024 * 1024:
            raise ValueError("plugin exceeds the host extraction limit")
        manifest_bytes = archive.read("manifest.json")
        signature = json.loads(archive.read("signature.json"))
        verify_signature(manifest_bytes, signature, publisher.read_text(encoding="utf-8"))

        manifest = json.loads(manifest_bytes)
        hashes = manifest.pop("files")
        source.pop("files")
        if manifest != source or not hashes or set(hashes) != names - {"manifest.json", "signature.json"}:
            raise ValueError("archive manifest does not match the source or contents")
        for name, expected in hashes.items():
            with archive.open(name) as entry:
                actual = hashlib.file_digest(entry, "sha256").hexdigest()
            if actual != expected:
                raise ValueError(f"invalid archive file hash for {name}")

    print(f"Verified {tag}, three release assets and {len(hashes)} signed package files.")


if __name__ == "__main__":
    try:
        if len(sys.argv) != 2:
            raise ValueError("usage: python3 tools/release/verify.py <version tag>")
        verify_release(sys.argv[1])
    except (BadZipFile, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"Release verification failed: {error}")
