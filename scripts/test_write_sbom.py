import importlib.util
import io
import json
import pathlib
import unittest
from unittest.mock import patch


SCRIPT = pathlib.Path(__file__).with_name("write-sbom.py")
SPEC = importlib.util.spec_from_file_location("write_sbom", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class WriteSBOMTests(unittest.TestCase):
    def packages(self):
        return [
            {
                "ImportPath": "streambridge/cmd/gateway",
                "Imports": ["streambridge/internal/app", "github.com/example/first"],
                "Module": {"Path": "streambridge", "Main": True},
            },
            {"ImportPath": "streambridge/internal/app", "Imports": ["github.com/example/first", "github.com/example/second"], "Module": {"Path": "streambridge", "Main": True}},
            {"ImportPath": "github.com/example/first", "Imports": ["github.com/example/second"], "Module": {"Path": "github.com/example/first", "Version": "v1.2.3", "Sum": "h1:sum"}},
            {"ImportPath": "github.com/example/second", "Imports": [], "Module": {"Path": "github.com/example/second", "Version": "v2.0.0"}},
            {"ImportPath": "fmt", "Imports": []},
        ]

    def test_builds_deterministic_module_graph_for_each_target(self):
        first = MODULE.build_bom(self.packages(), "linux-amd64-lite", "v1.0.0")
        repeated = MODULE.build_bom(self.packages(), "linux-amd64-lite", "v1.0.0")
        windows = MODULE.build_bom(self.packages(), "windows-amd64-lite", "v1.0.0")
        self.assertEqual(first, repeated)
        self.assertNotEqual(first["serialNumber"], windows["serialNumber"])
        refs = {component["name"]: component["bom-ref"] for component in first["components"]}
        self.assertEqual(set(refs), {"github.com/example/first", "github.com/example/second"})
        dependencies = {item["ref"]: item["dependsOn"] for item in first["dependencies"]}
        root = first["metadata"]["component"]["bom-ref"]
        self.assertEqual(
            dependencies[root],
            [refs["github.com/example/first"], refs["github.com/example/second"]],
        )
        self.assertEqual(dependencies[refs["github.com/example/first"]], [refs["github.com/example/second"]])
        self.assertEqual(dependencies[refs["github.com/example/second"]], [])
        changed_graph = self.packages()
        changed_graph[1]["Imports"] = ["github.com/example/first"]
        changed = MODULE.build_bom(changed_graph, "linux-amd64-lite", "v1.0.0")
        self.assertNotEqual(first["serialNumber"], changed["serialNumber"])
        self.assertEqual(first["bomFormat"], "CycloneDX")
        self.assertEqual(first["specVersion"], "1.5")
        self.assertEqual(json.loads(json.dumps(first)), first)

    def test_reads_concatenated_go_list_json(self):
        values = [{"ImportPath": "fmt"}, {"ImportPath": "os"}]
        stream = "\n".join(json.dumps(value) for value in values)
        with patch.object(MODULE.sys, "stdin", io.StringIO(stream)):
            self.assertEqual(list(MODULE.packages_from_stdin()), values)


if __name__ == "__main__":
    unittest.main()
