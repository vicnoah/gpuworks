#!/usr/bin/env python3
"""Layout of the inference template recipe directories (see CLAUDE.md here).

Each directory is an asset recipe or an optional import package. This test
checks what can be checked mechanically: file suffixes, file sizes and a
README in each directory. What a README says, and keeping one-off scripts
and results out, is left to review.
"""
from pathlib import Path
import unittest

HERE = Path(__file__).resolve().parent
OWN_FILES = {"CLAUDE.md", "AGENTS.md", "test_layout.py"}
ALLOWED_SUFFIXES = {".py", ".sh", ".patch", ".md", ".txt", ".json", ".yaml", ".yml"}
MAX_FILE_BYTES = 256 * 1024

# Directories that predate the README rule. A directory that gains a README
# must leave the list. The template_recipes_without_readme budget in
# scripts/arch-constraints.txt counts the directories themselves, so the
# list cannot grow without a recorded relaxation.
WITHOUT_README = {
    "ernie-image",
    "flash-next-sleep-pool",
    "mineru",
    "qwen4-h20-dflash2",
    "system-one",
}


def recipes():
    return sorted(p for p in HERE.iterdir() if p.is_dir() and p.name != "__pycache__")


def files(recipe):
    return sorted(p for p in recipe.rglob("*") if p.is_file() and "__pycache__" not in p.parts)


class LayoutTest(unittest.TestCase):
    def test_top_level_holds_only_recipe_directories(self):
        stray = [p.name for p in HERE.iterdir() if p.is_file() and p.name not in OWN_FILES]
        self.assertEqual(stray, [], "put files inside a recipe directory")

    def test_recipes_hold_only_source(self):
        for recipe in recipes():
            for path in files(recipe):
                rel = path.relative_to(HERE)
                with self.subTest(file=str(rel)):
                    self.assertIn(path.suffix, ALLOWED_SUFFIXES,
                                  f"{rel}: built output, archives, images and results do not belong here")
                    self.assertLessEqual(path.stat().st_size, MAX_FILE_BYTES,
                                         f"{rel} is over {MAX_FILE_BYTES} bytes")

    def test_every_new_recipe_has_a_readme(self):
        for recipe in recipes():
            with self.subTest(recipe=recipe.name):
                has_readme = (recipe / "README.md").is_file()
                if recipe.name in WITHOUT_README:
                    self.assertFalse(has_readme, f"{recipe.name} has a README now; remove it from WITHOUT_README")
                else:
                    self.assertTrue(has_readme, f"{recipe.name}/README.md is missing (see CLAUDE.md here)")

    def test_readme_exceptions_still_exist(self):
        names = {p.name for p in recipes()}
        self.assertEqual(sorted(WITHOUT_README - names), [], "remove deleted directories from WITHOUT_README")


if __name__ == "__main__":
    unittest.main()
