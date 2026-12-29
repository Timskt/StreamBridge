import importlib.util
import json
import pathlib
import tarfile
import tempfile
import unittest
import zipfile
from io import BytesIO


SCRIPT = pathlib.Path(__file__).with_name("audit-packages.py")
SPEC = importlib.util.spec_from_file_location("audit_packages", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class PackageAuditTests(unittest.TestCase):
    def test_credential_scan_allows_placeholders_and_rejects_secret_values(self):
        self.assertFalse(MODULE.contains_credential_like_material(b"password: ${CAMERA_PASSWORD}\n"))
        self.assertTrue(MODULE.contains_credential_like_material(b"password: unexpected-value\n"))
        self.assertTrue(MODULE.contains_credential_like_material(b"ghp_" + b"A" * 40))

    def test_embedded_editor_boolean_is_not_a_credential(self):
        option = b"{\n  secret: true, placeholder: 'value', wide: true,\n}"
        self.assertFalse(MODULE.contains_credential_like_material(option))
        self.assertTrue(MODULE.contains_credential_like_material(b"secret: true,\n"))
        self.assertTrue(MODULE.contains_credential_like_material(option.replace(b"true,", b"surprise,", 1)))
        self.assertTrue(MODULE.contains_credential_like_material(option.replace(b"true,", b"'true',", 1)))

    def test_audits_package_files_checksum_and_sbom_references(self):
        package_name = "streambridge-linux-amd64-lite"
        root_ref = "pkg:generic/streambridge@v1.0.0"
        dependency_ref = "pkg:golang/example.org/module@v1.2.3"
        bom = {
            "bomFormat": "CycloneDX",
            "specVersion": "1.5",
            "metadata": {
                "component": {
                    "bom-ref": root_ref,
                    "version": "v1.0.0",
                    "properties": [
                        {"name": "streambridge:target", "value": "linux-amd64-lite"}
                    ],
                }
            },
            "components": [{"bom-ref": dependency_ref}],
            "dependencies": [
                {"ref": root_ref, "dependsOn": [dependency_ref]},
                {"ref": dependency_ref, "dependsOn": []},
            ],
        }
        files = {
            f"{package_name}/README.md": b"readme",
            f"{package_name}/LICENSE": b"license",
            f"{package_name}/THIRD_PARTY_NOTICES.md": b"notices",
            f"{package_name}/configs/gateway.example.yaml": b"password: ${CAMERA_PASSWORD}\n",
            f"{package_name}/docs/operations.md": b"operations",
            f"{package_name}/docs/verification.md": b"verification",
            f"{package_name}/sbom.cdx.json": json.dumps(bom).encode(),
            f"{package_name}/streambridge": b"binary",
        }
        with tempfile.TemporaryDirectory() as directory:
            archive_path = pathlib.Path(directory) / (package_name + ".tar.gz")
            with tarfile.open(archive_path, "w:gz") as archive:
                for name, contents in files.items():
                    info = tarfile.TarInfo(name)
                    info.size = len(contents)
                    archive.addfile(info, BytesIO(contents))
            checksum = MODULE.hashlib.sha256(archive_path.read_bytes()).hexdigest()
            self.assertEqual(MODULE.audit_archive(archive_path, checksum), 1)
            with self.assertRaisesRegex(ValueError, "SHA-256"):
                MODULE.audit_archive(archive_path, "0" * 64)

    def test_rejects_archive_traversal(self):
        package_name = "streambridge-linux-amd64-lite"
        with tempfile.TemporaryDirectory() as directory:
            archive_path = pathlib.Path(directory) / (package_name + ".tar.gz")
            with tarfile.open(archive_path, "w:gz") as archive:
                info = tarfile.TarInfo(package_name + "/../escape")
                info.size = 1
                archive.addfile(info, BytesIO(b"x"))
            checksum = MODULE.hashlib.sha256(archive_path.read_bytes()).hexdigest()
            with self.assertRaisesRegex(ValueError, "unsafe path"):
                MODULE.audit_archive(archive_path, checksum)

    def test_audits_windows_zip_package(self):
        package_name = "streambridge-windows-amd64-lite"
        root_ref = "pkg:generic/streambridge@v1.0.0"
        dependency_ref = "pkg:golang/example.org/module@v1.2.3"
        bom = {
            "bomFormat": "CycloneDX",
            "specVersion": "1.5",
            "metadata": {
                "component": {
                    "bom-ref": root_ref,
                    "version": "v1.0.0",
                    "properties": [
                        {"name": "streambridge:target", "value": "windows-amd64-lite"}
                    ],
                }
            },
            "components": [{"bom-ref": dependency_ref}],
            "dependencies": [
                {"ref": root_ref, "dependsOn": [dependency_ref]},
                {"ref": dependency_ref, "dependsOn": []},
            ],
        }
        files = {
            f"{package_name}/README.md": b"readme",
            f"{package_name}/LICENSE": b"license",
            f"{package_name}/THIRD_PARTY_NOTICES.md": b"notices",
            f"{package_name}/configs/gateway.example.yaml": b"password: ${CAMERA_PASSWORD}\n",
            f"{package_name}/docs/operations.md": b"operations",
            f"{package_name}/docs/verification.md": b"verification",
            f"{package_name}/sbom.cdx.json": json.dumps(bom).encode(),
            f"{package_name}/streambridge.exe": b"binary",
        }
        with tempfile.TemporaryDirectory() as directory:
            archive_path = pathlib.Path(directory) / (package_name + ".zip")
            with zipfile.ZipFile(archive_path, "w") as archive:
                for name, contents in files.items():
                    archive.writestr(name, contents)
            checksum = MODULE.hashlib.sha256(archive_path.read_bytes()).hexdigest()
            self.assertEqual(MODULE.audit_archive(archive_path, checksum), 1)

    def test_rejects_zip_symbolic_link(self):
        package_name = "streambridge-windows-amd64-lite"
        with tempfile.TemporaryDirectory() as directory:
            archive_path = pathlib.Path(directory) / (package_name + ".zip")
            entry = zipfile.ZipInfo(package_name + "/link")
            entry.external_attr = 0o120777 << 16
            with zipfile.ZipFile(archive_path, "w") as archive:
                archive.writestr(entry, "../escape")
            checksum = MODULE.hashlib.sha256(archive_path.read_bytes()).hexdigest()
            with self.assertRaisesRegex(ValueError, "symbolic link"):
                MODULE.audit_archive(archive_path, checksum)


if __name__ == "__main__":
    unittest.main()
