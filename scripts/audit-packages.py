#!/usr/bin/env python3
"""Audit generated StreamBridge package archives without printing their contents."""

import hashlib
import json
import pathlib
import re
import sys
import tarfile
import zipfile


SAFE_SECRET_VALUES = {
    "changeme",
    "change-me",
    "example",
    "password",
    "replace-me",
    "your-password",
    "your_secret",
    "null",
}
TOKEN_PATTERN = re.compile(
    rb"(?i)(?:github_pat_[a-z0-9_]{30,}|gh[pousr]_[a-z0-9]{30,}|(?:token|skey)=([a-z0-9_=-]{40,}))"
)
ENV_PLACEHOLDER = rb"\$\{[a-z_][a-z0-9_]*\}"
URL_USERINFO = rb"[a-z0-9._~!$&'()*+,;=-]|%[0-9a-f]{2}|" + ENV_PLACEHOLDER
# Binaries can contain a scheme literal immediately followed by machine code.
# Match URL userinfo bytes and the environment placeholders used in examples.
AUTH_URL_PATTERN = re.compile(
    rb"(?i)\b(?:rtsp|rtsps|https?)://(?:" + URL_USERINFO + rb")*:((?:" + URL_USERINFO + rb"|:)+)@"
)
SECRET_FIELD_PATTERN = re.compile(
    rb"(?im)^\s*(password|passwd|secret|secret_key|token)\s*:\s*(['\"]?)([^'\"\s#]+)"
)


def contains_credential_like_material(data):
    if TOKEN_PATTERN.search(data):
        return True
    for match in AUTH_URL_PATTERN.finditer(data):
        raw_value = match.group(1)
        if not re.fullmatch(ENV_PLACEHOLDER, raw_value, re.IGNORECASE) and raw_value.decode("ascii").lower() not in SAFE_SECRET_VALUES:
            return True
    for match in SECRET_FIELD_PATTERN.finditer(data):
        field, quote, value_bytes = match.groups()
        # The embedded editor marks some input fields with a boolean option.
        # A same-line placeholder property distinguishes it from a YAML value.
        if (field == b"secret" and not quote and value_bytes == b"true," and
                data.startswith(b" placeholder:", match.end())):
            continue
        raw_value = value_bytes.decode("ascii", errors="ignore")
        value = raw_value.strip("{}<>$").lower()
        if not raw_value.startswith("${") and value not in SAFE_SECRET_VALUES:
            return True
    return False


def archive_members(path):
    if path.name.endswith(".zip"):
        with zipfile.ZipFile(path) as archive:
            for member in archive.infolist():
                mode = member.external_attr >> 16
                if mode and (mode & 0o170000) == 0o120000:
                    raise ValueError("archive contains a symbolic link")
                yield member.filename, b"" if member.is_dir() else archive.read(member)
        return
    with tarfile.open(path, mode="r:gz") as archive:
        for member in archive.getmembers():
            if member.issym() or member.islnk():
                raise ValueError("archive contains a link")
            if member.isfile():
                source = archive.extractfile(member)
                if source is None:
                    raise ValueError("archive member cannot be read")
                yield member.name, source.read()
            elif member.isdir():
                yield member.name, b""
            else:
                raise ValueError("archive contains an unsupported file type")


def audit_archive(path, expected_checksum):
    package_name = path.name.removesuffix(".tar.gz").removesuffix(".zip")
    if not re.fullmatch(r"streambridge-[a-z0-9-]+", package_name):
        raise ValueError("unexpected package archive name")
    actual_checksum = hashlib.sha256(path.read_bytes()).hexdigest()
    if actual_checksum != expected_checksum:
        raise ValueError("SHA-256 does not match SHA256SUMS")

    members = {}
    for name, contents in archive_members(path):
        pure_name = pathlib.PurePosixPath(name)
        if pure_name.is_absolute() or ".." in pure_name.parts or not pure_name.parts:
            raise ValueError("archive contains an unsafe path")
        if pure_name.parts[0] != package_name:
            raise ValueError("archive members do not share the package root")
        if name in members:
            raise ValueError("archive contains duplicate paths")
        if contains_credential_like_material(contents):
            raise ValueError(f"credential-like material found in {name}")
        members[name] = contents

    root = package_name + "/"
    required = {
        root + "README.md",
        root + "LICENSE",
        root + "THIRD_PARTY_NOTICES.md",
        root + "configs/gateway.example.yaml",
        root + "configs/workflows.example.yaml",
        root + "docs/operations.md",
        root + "docs/verification.md",
        root + "docs/canvas-widgets.md",
        root + "docs/appearance-conditions.md",
        root + "docs/asset-storyboard.md",
        root + "tools/fleet/README.md",
        root + "tools/telemetry/README.md",
        root + "sbom.cdx.json",
    }
    if package_name.startswith("streambridge-windows-"):
        required.update({
            root + "streambridge.exe",
            root + "deploy/windows/install.ps1",
            root + "deploy/windows/task-watch.ps1",
        })
    else:
        required.add(root + "streambridge")
    missing = required.difference(members)
    if missing:
        raise ValueError("archive is missing required package files")

    bom = json.loads(members[root + "sbom.cdx.json"])
    if bom.get("bomFormat") != "CycloneDX" or bom.get("specVersion") != "1.5":
        raise ValueError("package SBOM is not CycloneDX 1.5")
    target = package_name.removeprefix("streambridge-")
    root_component = bom.get("metadata", {}).get("component", {})
    if root_component.get("properties") != [{"name": "streambridge:target", "value": target}]:
        raise ValueError("SBOM target does not match package target")
    if not root_component.get("version") or not bom.get("components"):
        raise ValueError("SBOM root version or dependency components are missing")

    refs = {root_component.get("bom-ref")}
    refs.update(component.get("bom-ref") for component in bom["components"])
    if None in refs or len(refs) != len(bom["components"]) + 1:
        raise ValueError("SBOM contains missing or duplicate component references")
    dependencies = bom.get("dependencies", [])
    dependency_refs = [entry.get("ref") for entry in dependencies]
    if len(set(dependency_refs)) != len(dependency_refs) or set(dependency_refs) != refs:
        raise ValueError("SBOM dependency entries do not match component references")
    for entry in dependencies:
        if not set(entry.get("dependsOn", [])).issubset(refs):
            raise ValueError("SBOM contains an unresolved dependency reference")
    return len(bom["components"])


def audit_directory(directory):
    directory = pathlib.Path(directory)
    checksum_file = directory / "SHA256SUMS"
    checksums = {}
    for line in checksum_file.read_text(encoding="ascii").splitlines():
        match = re.fullmatch(r"([0-9a-f]{64})  ([A-Za-z0-9._-]+)", line)
        if not match:
            raise ValueError("SHA256SUMS contains an invalid line")
        checksum, filename = match.groups()
        if filename in checksums:
            raise ValueError("SHA256SUMS contains a duplicate archive")
        checksums[filename] = checksum
    if not checksums:
        raise ValueError("SHA256SUMS is empty")

    for filename, checksum in sorted(checksums.items()):
        path = directory / filename
        if not path.is_file() or path.is_symlink():
            raise ValueError(f"package archive is missing or unsafe: {filename}")
        component_count = audit_archive(path, checksum)
        print(f"Audited {filename}: {component_count} SBOM modules")

def main():
    if len(sys.argv) != 2:
        raise SystemExit("Usage: audit-packages.py PACKAGE_DIRECTORY")
    audit_directory(sys.argv[1])


if __name__ == "__main__":
    main()
