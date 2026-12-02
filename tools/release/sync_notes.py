"""Sync main's release notes to the published version in the source manifest."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


ROOT = Path(__file__).resolve().parents[2]


def sync_notes():
    manifest_path = ROOT / "manifest.source.json"
    version = json.loads(manifest_path.read_text(encoding="utf-8"))["version"]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("invalid release version in the source manifest")
    tag = f"v{version}"
    repository = os.environ["GITHUB_REPOSITORY"]
    api_url = os.environ["GITHUB_API_URL"].rstrip("/")
    request = Request(f"{api_url}/repos/{repository}/releases/tags/{tag}", headers={
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {os.environ['GH_TOKEN']}",
        "X-GitHub-Api-Version": "2022-11-28",
    })
    try:
        with urlopen(request, timeout=20) as response:
            release = json.load(response)
    except HTTPError as error:
        if error.code == 404:
            print(f"No published release for {tag}. Skipping.")
            return
        raise RuntimeError(f"GitHub release lookup for {tag} failed with HTTP {error.code}") from error

    if release["tag_name"] != tag:
        raise ValueError("GitHub returned a release for an unexpected tag")
    if release["draft"]:
        print(f"Release {tag} is a draft. Skipping.")
        return

    notes_path = ROOT / "releases" / "RELEASE_NOTES.md"
    notes = notes_path.read_text(encoding="utf-8")
    if release["body"] == notes:
        print(f"Release {tag} already has these notes.")
        return
    subprocess.run(["gh", "release", "edit", tag, "--repo", repository,
                    "--notes-file", str(notes_path)], check=True, timeout=60)
    print(f"Updated release notes for {tag}.")


if __name__ == "__main__":
    try:
        sync_notes()
    except (KeyError, OSError, RuntimeError, ValueError, URLError, subprocess.SubprocessError) as error:
        sys.exit(f"Release notes sync failed: {error}")
