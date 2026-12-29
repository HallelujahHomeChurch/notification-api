#!/usr/bin/env python3
"""Use the immutable image config digest across Docker storage implementations."""
import hashlib
import json
import re
from pathlib import PurePosixPath
import subprocess
import sys
import tarfile
import tempfile


def archive_config_digest(path, image):
    with tarfile.open(path, "r:*") as archive:
        members = archive.getmembers()
        names = [member.name for member in members]
        if len(set(names)) != len(names) or any(
            name.startswith("/") or ".." in PurePosixPath(name).parts for name in names
        ) or any(not (member.isfile() or member.isdir()) for member in members):
            raise ValueError("unsafe image archive")

        def read(name):
            member = archive.getmember(name)
            if not member.isfile() or member.size > 1024 * 1024:
                raise ValueError("invalid image metadata")
            return archive.extractfile(member).read()

        manifest = json.loads(read("manifest.json"))
        if len(manifest) != 1 or not (manifest[0]["RepoTags"] == [image] or
            (manifest[0]["RepoTags"] in (None, []) and re.fullmatch(r".+@sha256:[0-9a-f]{64}", image))):
            raise ValueError("unexpected image archive tags")
        config = read(manifest[0]["Config"])
        metadata = json.loads(config)
        if metadata.get("os") != "linux" or metadata.get("architecture") != "amd64":
            raise ValueError("image platform must be linux/amd64")
        if any(not archive.getmember(layer).isfile() for layer in manifest[0]["Layers"]):
            raise ValueError("missing image layer")
        return "sha256:" + hashlib.sha256(config).hexdigest()


def image_config_digest(image):
    with tempfile.TemporaryDirectory() as directory:
        path = directory + "/image.tar"
        subprocess.run(["docker", "image", "save", "--output", path, image], check=True)
        return archive_config_digest(path, image)


def verify_serving_image(image, expected):
    if not re.fullmatch(r"alive\.azurecr\.io/alive/notification-api@sha256:[0-9a-f]{64}", image) or not re.fullmatch(r"sha256:[0-9a-f]{64}", expected):
        raise ValueError("immutable serving identity required")
    def inspect(reference):
        return json.loads(subprocess.check_output(["docker", "buildx", "imagetools", "inspect", "--raw", reference]))

    manifest = inspect(image)
    identities = []
    if "manifests" in manifest:
        entries = manifest["manifests"]
        if manifest.get("mediaType") not in ("application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json") or not isinstance(entries, list):
            raise ValueError("invalid serving image index")
        runtime = [entry for entry in entries if entry.get("platform") == {"os": "linux", "architecture": "amd64"}]
        if len(runtime) != 1:
            raise ValueError("serving index must contain exactly one linux/amd64 image")
        digest = runtime[0].get("digest", "")
        seen = set()
        for entry in entries:
            value = entry.get("digest", "")
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", value) or value in seen:
                raise ValueError("invalid or duplicate index digest")
            seen.add(value)
            if entry is not runtime[0] and (entry.get("platform") != {"os": "unknown", "architecture": "unknown"} or
                entry.get("annotations", {}).get("vnd.docker.reference.type") != "attestation-manifest" or
                entry.get("annotations", {}).get("vnd.docker.reference.digest") != digest):
                raise ValueError("unexpected serving index platform or attestation")
        manifest = inspect(image.split("@", 1)[0] + "@" + digest)
        identities.append(image.split("@", 1)[1])
    config = manifest.get("config", {}).get("digest", "")
    if "manifests" in manifest or not re.fullmatch(r"sha256:[0-9a-f]{64}", config):
        raise ValueError("invalid serving image config")
    identities.append(config)
    if expected not in identities:
        raise ValueError("serving image does not match retained provenance")


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "--verify-serving":
        verify_serving_image(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 2:
        print(image_config_digest(sys.argv[1]))
    elif len(sys.argv) == 3:
        print(archive_config_digest(sys.argv[1], sys.argv[2]))
    else:
        sys.exit("usage: image_config_digest.py IMAGE | ARCHIVE IMAGE")
