import tempfile
import unittest
from pathlib import Path

from overlay import inventory


class Registration(unittest.TestCase):
    def test_new_parser_is_metadata_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            pkg = Path(tmp) / "pkg/ai"
            pkg.mkdir(parents=True)
            (pkg / "ai.go").write_text("parsers := []Parser{\n\t\tExample(config),\n\t}")
            (pkg / "example.go").write_text(
                "func (g Example) Parse(ctx context.Context) (Heartbeats, error) {\n"
                " return parseGenericProvider(ctx, g, config, paths)\n}\n")
            self.assertEqual(inventory(Path(tmp)), {"Example": ("example.go", "parseGenericProvider")})
            self.assertEqual(len(list(pkg.iterdir())), 2)

    def test_unknown_factory_requires_review(self):
        with tempfile.TemporaryDirectory() as tmp:
            pkg = Path(tmp) / "pkg/ai"
            pkg.mkdir(parents=True)
            (pkg / "ai.go").write_text("parsers := []Parser{\n\t\tfactory(config),\n\t}")
            with self.assertRaises(KeyError):
                inventory(Path(tmp))


if __name__ == "__main__":
    unittest.main()
