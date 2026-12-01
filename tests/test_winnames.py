import contextlib
import io
import os
import tempfile
import unittest

from lumio_winnames.core import collisions, component_issues, rename_suggestion, scan_paths
from lumio_winnames import cli


def rules(name):
    return {r for r, _, _ in component_issues(name)}


class Rules(unittest.TestCase):
    def test_reserved(self):
        for n in ("CON", "con.txt", "Nul.tar.gz", "COM1", "lpt9.log", "aux "):
            self.assertIn("reserved-name", rules(n), n)
        for n in ("console", "com10", "CONFIG", "nul_x"):
            self.assertNotIn("reserved-name", rules(n), n)

    def test_illegal_and_trailing(self):
        self.assertIn("illegal-char", rules("a:b"))
        self.assertIn("illegal-char", rules('what?.txt'))
        self.assertIn("trailing-dot-space", rules("report."))
        self.assertIn("trailing-dot-space", rules("report "))
        self.assertIn("leading-space", rules(" x"))
        self.assertIn("control-char", rules("a\x01b"))
        self.assertEqual(rules("normal-file_1.txt"), set())
        self.assertEqual(rules(".gitignore"), set())

    def test_long_name_counts_utf16(self):
        self.assertIn("name-too-long", rules("a" * 256))
        self.assertNotIn("name-too-long", rules("a" * 255))
        self.assertIn("name-too-long", rules("\U0001F600" * 128))  # 2 UTF-16 units each

    def test_suggestion(self):
        self.assertEqual(rename_suggestion("a:b?.txt"), "a_b_.txt")
        self.assertEqual(rename_suggestion("report. "), "report")
        self.assertEqual(rename_suggestion("CON.txt"), "CON_.txt")
        self.assertEqual(rename_suggestion("..."), "_")
        for n in ("a:b?.txt", "report. ", "CON.txt", "aux", " lead", "x|y"):
            self.assertEqual(rules(rename_suggestion(n)) - {"name-too-long"}, set(), n)

    def test_collisions(self):
        out = collisions(["a/Readme.md", "a/README.md", "b/Readme.md"])
        self.assertEqual([i.path for i in out], ["a/Readme.md"])  # sorted order: README.md is first, Readme.md collides
        self.assertEqual(len(out), 1)
        # NFC vs NFD
        self.assertEqual(len(collisions(["caf\u00e9", "cafe\u0301"])), 1)
        # same name in different folders is fine
        self.assertEqual(collisions(["a/x", "b/x"]), [])

    def test_path_length(self):
        long_rel = "d/" * 100 + "f.txt"
        got = {i.rule for i in scan_paths([long_rel], 100)}
        self.assertIn("path-too-long", got)
        self.assertNotIn("path-too-long", {i.rule for i in scan_paths(["a.txt"], 20)})


class Cli(unittest.TestCase):
    def run_cli(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = cli.main(list(args))
        return rc, out.getvalue(), err.getvalue()

    def make(self, d, files):
        for f in files:
            p = os.path.join(d, *f.split("/"))
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, "w") as fh:
                fh.write("x")

    @unittest.skipIf(os.name == "nt", "these names cannot be created on Windows")
    def test_scan_reports_and_exit_code(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(d, ["ok.txt", "bad:name.txt", "dir/NUL", "trail."])
            rc, out, _ = self.run_cli(d)
            self.assertEqual(rc, 1)
            self.assertIn("illegal-char", out)
            self.assertIn("reserved-name", out)
            self.assertIn("trailing-dot-space", out)

    def test_clean_folder_exit_zero(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(d, ["a.txt", "sub/b.txt"])
            rc, out, _ = self.run_cli(d)
            self.assertEqual(rc, 0)
            self.assertIn("No Windows naming problems", out)

    def test_not_a_folder(self):
        rc, _, err = self.run_cli("/definitely/not/here")
        self.assertEqual(rc, 2)

    @unittest.skipIf(os.name == "nt", "these names cannot be created on Windows")
    def test_fix_changes_nothing_apply_renames_and_never_overwrites(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(d, ["a:b.txt", "a_b.txt", "dir:x/f?.txt"])
            before = sorted(os.listdir(d))
            rc, out, _ = self.run_cli(d, "--fix")
            self.assertEqual(sorted(os.listdir(d)), before)
            self.assertIn("->", out)
            rc, out, _ = self.run_cli(d, "--apply", "--yes")
            names = sorted(os.listdir(d))
            self.assertIn("a_b.txt", names)
            self.assertIn("a_b_2.txt", names)          # did not overwrite the existing a_b.txt
            self.assertNotIn("a:b.txt", names)
            self.assertIn("dir_x", names)
            self.assertEqual(os.listdir(os.path.join(d, "dir_x")), ["f_.txt"])
            for n in ("a_b.txt", "a_b_2.txt"):
                with open(os.path.join(d, n)) as fh:
                    self.assertEqual(fh.read(), "x")

    @unittest.skipIf(os.name == "nt", "these names cannot be created on Windows")
    def test_apply_without_yes_cancels_on_no_input(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(d, ["a:b.txt"])
            import sys
            old = sys.stdin
            sys.stdin = io.StringIO("")
            try:
                rc, out, _ = self.run_cli(d, "--apply")
            finally:
                sys.stdin = old
            self.assertEqual(rc, 1)
            self.assertIn("a:b.txt", os.listdir(d))

    def test_json_output(self):
        import json
        with tempfile.TemporaryDirectory() as d:
            self.make(d, ["a.txt"])
            rc, out, _ = self.run_cli(d, "--json")
            data = json.loads(out)
            self.assertEqual(data["issues"], [])
            self.assertEqual(data["scanned"], 1)


if __name__ == "__main__":
    unittest.main()
