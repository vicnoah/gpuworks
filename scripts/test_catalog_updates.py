import subprocess
import tempfile
import unittest
from pathlib import Path

from catalog_updates import MODELS, changed_models, dependencies, package_roots


class CatalogUpdatesTest(unittest.TestCase):
    def test_changed_component_is_packaged_with_its_parent(self):
        models = {
            "org/main": {"specs": [{"components": [{"model_id": "org/draft"}]}]},
            "org/draft": {"specs": []},
        }
        roots, components = package_roots(["org/draft"], models)
        self.assertEqual(roots, ["org/main"])
        self.assertEqual(components, ["org/draft"])
        self.assertEqual(dependencies("org/main", models), {"org/main", "org/draft"})

    def test_diff_finds_updated_and_removed_models(self):
        with tempfile.TemporaryDirectory() as temp:
            source = Path(temp)
            subprocess.run(["git", "init", "-q", str(source)], check=True)
            current = source / MODELS / "org" / "current" / "model.yaml"
            removed = source / MODELS / "org" / "removed" / "model.yaml"
            current.parent.mkdir(parents=True)
            removed.parent.mkdir(parents=True)
            current.write_text("model_id: org/current\n", encoding="utf-8")
            removed.write_text("model_id: org/removed\n", encoding="utf-8")
            subprocess.run(["git", "-C", str(source), "add", "."], check=True)
            subprocess.run(["git", "-C", str(source), "-c", "user.name=Test",
                            "-c", "user.email=test@example.com", "commit", "-qm", "baseline"], check=True)
            base = subprocess.check_output(["git", "-C", str(source), "rev-parse", "HEAD"], text=True).strip()
            self.assertEqual(changed_models(source, base), ([], [], False))
            current.write_text("model_id: org/current\nspecs: []\n", encoding="utf-8")
            removed.unlink()
            subprocess.run(["git", "-C", str(source), "add", "-A"], check=True)
            subprocess.run(["git", "-C", str(source), "-c", "user.name=Test",
                            "-c", "user.email=test@example.com", "commit", "-qm", "update"], check=True)
            self.assertEqual(changed_models(source, base), (["org/current"], ["org/removed"], True))


if __name__ == "__main__":
    unittest.main()
