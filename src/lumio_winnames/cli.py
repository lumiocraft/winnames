from __future__ import annotations

import argparse
import json
import os
import sys

from . import __version__
from .core import Issue, rename_suggestion, scan_paths, component_issues


def walk(root):
    """All files and folders under root as '/'-separated relative paths. Symlinks are listed, never followed."""
    out = []
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
        rel = os.path.relpath(dirpath, root)
        base = "" if rel == "." else rel.replace(os.sep, "/")
        for n in dirnames + filenames:
            out.append(f"{base}/{n}" if base else n)
    return out


def plan_renames(rel_paths):
    """Rename plan for fixable components only, shallowest folders first. Never proposes an overwrite."""
    taken = {p.lower() for p in rel_paths}
    plan = []
    renamed = {}
    for p in sorted(rel_paths, key=lambda x: x.count("/")):
        parts = p.split("/")
        parent_old = "/".join(parts[:-1])
        parent_new = renamed.get(parent_old, parent_old)
        name = parts[-1]
        if any(True for _ in component_issues(name)) and not any(r == "name-too-long" for r, _, _ in component_issues(name)):
            new = rename_suggestion(name)
            cand = f"{parent_new}/{new}" if parent_new else new
            n = 2
            stem, dot, ext = new.partition(".")
            while cand.lower() in taken and cand != p:
                new2 = f"{stem}_{n}{dot}{ext}"
                cand = f"{parent_new}/{new2}" if parent_new else new2
                n += 1
            taken.add(cand.lower())
            renamed[p] = cand
            plan.append((f"{parent_new}/{name}" if parent_new else name, cand))
        else:
            renamed[p] = f"{parent_new}/{name}" if parent_new else name
    return plan


def main(argv=None):
    ap = argparse.ArgumentParser(prog="lumio-winnames",
        description="Find file names that break on Windows or when files move between Windows, Linux and macOS.")
    ap.add_argument("root", nargs="?", default=".", help="folder to scan (default: current folder)")
    ap.add_argument("--json", action="store_true", help="machine-readable output")
    ap.add_argument("--fix", action="store_true", help="print a rename plan, change nothing")
    ap.add_argument("--apply", action="store_true", help="carry out the rename plan after you type yes (never overwrites)")
    ap.add_argument("--yes", action="store_true", help="with --apply, skip the confirmation question")
    ap.add_argument("--version", action="version", version=__version__)
    a = ap.parse_args(argv)
    if not os.path.isdir(a.root):
        print(f"lumio-winnames: not a folder: {a.root}", file=sys.stderr)
        return 2
    root = os.path.abspath(a.root)
    rels = walk(root)
    issues = scan_paths(rels, len(root))
    if a.json:
        print(json.dumps({"root": root, "scanned": len(rels), "issues": [i.__dict__ for i in issues]}, indent=2))
    else:
        print(f"Scanned {len(rels)} items under {root}")
        for i in issues:
            print(f"  [{i.rule}] {i.path}\n      {i.detail}")
        print(f"{len(issues)} problem(s) found." if issues else "No Windows naming problems found.")
    if a.fix or a.apply:
        plan = plan_renames(rels)
        if not plan:
            print("\nNothing can be renamed automatically.")
        else:
            print(f"\nRename plan ({len(plan)} item(s)); nothing is overwritten:")
            for old, new in plan:
                print(f"  {old}  ->  {new}")
        if a.apply and plan:
            if not a.yes:
                try:
                    ok = input("Type yes to rename: ").strip().lower() == "yes"
                except EOFError:
                    ok = False
                if not ok:
                    print("Cancelled. Nothing was renamed.")
                    return 1
            done = 0
            # shallow first: parents are renamed before their children, so recompute child paths as we go
            mapping = {}
            for old, new in plan:
                cur = old
                for src, dst in mapping.items():
                    if cur == src or cur.startswith(src + "/"):
                        cur = dst + cur[len(src):]
                dst_new = new
                for src, dst in mapping.items():
                    if dst_new == src or dst_new.startswith(src + "/"):
                        dst_new = dst + dst_new[len(src):]
                s, d = os.path.join(root, *cur.split("/")), os.path.join(root, *dst_new.split("/"))
                if os.path.lexists(d):
                    print(f"  skipped (target exists): {cur}", file=sys.stderr)
                    continue
                os.rename(s, d)
                mapping[old] = new
                done += 1
            print(f"Renamed {done} item(s). Names that need a manual decision were left alone.")
    return 1 if issues else 0


if __name__ == "__main__":
    sys.exit(main())
