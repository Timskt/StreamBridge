#!/usr/bin/env python3
"""Write a deterministic CycloneDX SBOM from `go list -deps -json`."""

import argparse
import json
import pathlib
import sys
import uuid


NAMESPACE = uuid.UUID("0bd44186-2c6d-57f1-9a9c-8204de79bd21")


def packages_from_stdin():
    decoder = json.JSONDecoder()
    pending = ""
    while chunk := sys.stdin.read(65536):
        pending += chunk
        position = 0
        while True:
            while position < len(pending) and pending[position].isspace():
                position += 1
            if position == len(pending):
                pending = ""
                break
            try:
                item, end = decoder.raw_decode(pending, position)
            except json.JSONDecodeError:
                pending = pending[position:]
                break
            yield item
            position = end
    if pending.strip():
        position = 0
        while position < len(pending):
            while position < len(pending) and pending[position].isspace():
                position += 1
            if position == len(pending):
                break
            item, position = decoder.raw_decode(pending, position)
            yield item


def module_component(package):
    module = package.get("Module")
    if not module:
        return None
    replacement = module.get("Replace") or {}
    path = replacement.get("Path") or module.get("Path")
    if not path or path == "streambridge":
        return None
    version = replacement.get("Version") or module.get("Version") or "local-replacement"
    purl = "pkg:golang/" + path + "@" + version
    component = {
        "type": "library",
        "bom-ref": purl,
        "name": path,
        "version": version,
        "purl": purl,
    }
    properties = []
    if module.get("Sum"):  # Go's h1 sum is an integrity identifier, not a SHA-256 hash.
        properties.append({"name": "streambridge:go-module-sum", "value": module["Sum"]})
    if replacement:
        properties.append({"name": "streambridge:go-replacement", "value": replacement.get("Path", "local")})
    if properties:
        component["properties"] = properties
    return component


def build_bom(packages, target, version):
    packages = list(packages)
    components_by_ref = {}
    module_by_package = {}
    main_module_paths = {
        package.get("Module", {}).get("Path")
        for package in packages
        if package.get("Module", {}).get("Main")
    }
    for package in packages:
        component = module_component(package)
        if component:
            components_by_ref[component["bom-ref"]] = component
            module_by_package[package["ImportPath"]] = component["bom-ref"]

    module_dependencies = {ref: set() for ref in components_by_ref}
    root_dependencies = set()
    for package in packages:
        source_ref = module_by_package.get(package["ImportPath"])
        source_is_main_module = package.get("Module", {}).get("Path") in main_module_paths
        for import_path in package.get("Imports", []):
            dependency = module_by_package.get(import_path)
            if not dependency:
                continue
            if source_ref and dependency != source_ref:
                module_dependencies[source_ref].add(dependency)
            elif source_is_main_module:
                root_dependencies.add(dependency)
    root_purl = "pkg:generic/streambridge@" + version
    root = {
        "type": "application",
        "bom-ref": root_purl,
        "name": "streambridge",
        "version": version,
        "purl": root_purl,
        "properties": [{"name": "streambridge:target", "value": target}],
    }
    refs = [root_purl, *sorted(components_by_ref)]
    edge_identity = [
        ref + " -> " + " ".join(sorted(module_dependencies[ref]))
        for ref in sorted(components_by_ref)
    ]
    edge_identity.append(root_purl + " -> " + " ".join(sorted(root_dependencies)))
    identity = "\n".join([target, *refs, *edge_identity])
    serial = uuid.uuid5(NAMESPACE, identity)
    dependencies = [{"ref": root_purl, "dependsOn": sorted(root_dependencies)}]
    dependencies.extend(
        {"ref": ref, "dependsOn": sorted(module_dependencies[ref])}
        for ref in sorted(components_by_ref)
    )
    return {
        "$schema": "https://cyclonedx.org/schema/bom-1.5.schema.json",
        "bomFormat": "CycloneDX",
        "specVersion": "1.5",
        "serialNumber": "urn:uuid:" + str(serial),
        "version": 1,
        "metadata": {"component": root},
        "components": [components_by_ref[ref] for ref in sorted(components_by_ref)],
        "dependencies": dependencies,
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--target", required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=pathlib.Path, required=True)
    args = parser.parse_args()
    bom = build_bom(packages_from_stdin(), args.target, args.version)
    args.output.write_text(json.dumps(bom, ensure_ascii=False, sort_keys=True, indent=2) + "\n", encoding="utf-8")
    print(f"Wrote {args.output} with {len(bom['components'])} Go modules")


if __name__ == "__main__":
    main()
