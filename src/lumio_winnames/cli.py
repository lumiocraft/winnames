from __future__ import annotations

import argparse
import json
import os
import sys

from . import __version__
from .core import component_issues, fold_key, rename_suggestion, scan_paths, utf16_len


def walk(root):
    """Return (paths, errors). Paths are '/'-separated and relative to root. Symlinks are listed, never followed.
    errors lists folders that could not be read, so a partial scan is never reported as clean."""
    out, errors = [], []

    def onerror(exc):
        errors.append(f"{getattr(exc, 'filename', None) or root}: {exc.strerror or exc}")

    for dirpath, dirnames, filenames in os.walk(root, followlinks=False, onerror=onerror):
        rel = os.path.relpath(dirpath, root)
        base = "" if rel == "." else rel.replace(os.sep, "/")
        for n in dirnames + filenames:
            out.append(f"{base}/{n}" if base else n)
    return out, errors


def plan_renames(rel_paths):
    """Rename plan for fixable components only, shallowest folders first. Never proposes an overwrite:
    a taken name gets _2, _3, ... until it is free."""
    taken = {fold_key(p) for p in rel_paths}
    plan, renamed = [], {}
    for p in sorted(rel_paths, key=lambda x: x.count("/")):
        parts = p.split("/")
        parent_old = "/".join(parts[:-1])
        parent_new = renamed.get(parent_old, parent_old)
        name = parts[-1]
        rules = {r for r, _, _ in component_issues(name)}
        current = f"{parent_new}/{name}" if parent_new else name
        if rules and "name-too-long" not in rules:
            new = rename_suggestion(name)
            stem, dot, ext = new.partition(".")
            cand = f"{parent_new}/{new}" if parent_new else new
            n = 2
            while fold_key(cand) in taken and fold_key(cand) != fold_key(p):
                new2 = f"{stem}_{n}{dot}{ext}"
                cand = f"{parent_new}/{new2}" if parent_new else new2
                n += 1
            taken.add(fold_key(cand))
            renamed[p] = cand
            plan.append((current, cand))
        else:
            renamed[p] = current
    return plan


def apply_plan(root, plan):
    """Rename items one by one. Returns (done, failed) where failed is a list of (path, reason)."""
    done, failed, mapping = [], [], {}

    def remap(path):
        for src, dst in mapping.items():
            if path == src or path.startswith(src + "/"):
                return dst + path[len(src):]
        return path

    for old, new in plan:
        cur, target = remap(old), remap(new)
        s, d = os.path.join(root, *cur.split("/")), os.path.join(root, *target.split("/"))
        if os.path.lexists(d):
            failed.append((cur, "target already exists, left alone"))
            continue
        try:
            os.rename(s, d)
        except OSError as exc:
            failed.append((cur, exc.strerror or str(exc)))
            continue
        mapping[old] = new
        done.append((cur, target))
    return done, failed


def main(argv=None):
    ap = argparse.ArgumentParser(prog="lumio-winnames",
        description="Find file names that break on Windows or when files move between Windows, Linux and macOS.")
    ap.add_argument("root", nargs="?", default=".", help="folder to scan (default: current folder)")
    ap.add_argument("--json", action="store_true",
                    help="print one JSON document on stdout (issues, unreadable folders, rename plan and results)")
    ap.add_argument("--fix", action="store_true", help="show a rename plan, change nothing")
    ap.add_argument("--apply", action="store_true", help="carry out the rename plan after you type yes (never overwrites)")
    ap.add_argument("--yes", action="store_true", help="with --apply, skip the confirmation question")
    ap.add_argument("--version", action="version", version=__version__)
    a = ap.parse_args(argv)
    if not os.path.isdir(a.root):
        print(f"lumio-winnames: not a folder: {a.root}", file=sys.stderr)
        return 2
    if a.json and a.apply and not a.yes:
        print("lumio-winnames: --json with --apply needs --yes (there is no prompt in JSON mode)", file=sys.stderr)
        return 2
    root = os.path.abspath(a.root)
    rels, errors = walk(root)
    issues = scan_paths(rels, utf16_len(root))
    result = {"root": root, "scanned": len(rels), "issues": [i.__dict__ for i in issues], "unreadable": errors}
    say = (lambda *x, **k: None) if a.json else print

    say(f"Scanned {len(rels)} items under {root}")
    for i in issues:
        say(f"  [{i.rule}] {i.path}\n      {i.detail}")
    for e in errors:
        print(f"lumio-winnames: could not read {e}", file=sys.stderr)
    say(f"{len(issues)} problem(s) found." if issues else
        ("No Windows naming problems found." if not errors else "No problems in the folders that could be read."))
    if errors:
        say(f"WARNING: {len(errors)} folder(s) could not be read, so this scan is incomplete.")

    failed_any = False
    if a.fix or a.apply:
        plan = plan_renames(rels)
        result["rename_plan"] = [{"from": o, "to": n} for o, n in plan]
        if not plan:
            say("\nNothing can be renamed automatically.")
        else:
            say(f"\nRename plan ({len(plan)} item(s)); nothing is overwritten:")
            for old, new in plan:
                say(f"  {old}  ->  {new}")
        if a.apply and plan:
            if not a.yes:
                try:
                    ok = input("Type yes to rename: ").strip().lower() == "yes"
                except EOFError:
                    ok = False
                if not ok:
                    print("Cancelled. Nothing was renamed.")
                    return 1
            done, failed = apply_plan(root, plan)
            result["renamed"] = [{"from": o, "to": n} for o, n in done]
            result["failed"] = [{"path": p, "reason": r} for p, r in failed]
            failed_any = bool(failed)
            say(f"Renamed {len(done)} of {len(plan)} item(s).")
            for p, r in failed:
                say(f"  FAILED {p}: {r}")
            say("Names that need a manual decision were left alone. Re-run to check the result.")
    if a.json:
        print(json.dumps(result, indent=2))
    return 1 if (issues or errors or failed_any) else 0


if __name__ == "__main__":
    sys.exit(main())
