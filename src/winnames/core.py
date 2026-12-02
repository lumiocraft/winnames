"""Rules for file names that break on Windows, or when files move between Windows and Linux/macOS.

Pure functions, no file access, so the same rules run (and are tested) on every platform.
"""
from __future__ import annotations

import unicodedata
from dataclasses import dataclass

RESERVED = {"CON", "PRN", "AUX", "NUL", *{f"COM{i}" for i in range(1, 10)}, *{f"LPT{i}" for i in range(1, 10)},
            "COM\u00b9", "COM\u00b2", "COM\u00b3", "LPT\u00b9", "LPT\u00b2", "LPT\u00b3"}
ILLEGAL = '<>:"|?*\\'
MAX_PATH = 260          # classic limit, counted for the full path including the drive prefix
MAX_COMPONENT = 255     # per name, in UTF-16 units on NTFS


@dataclass(frozen=True)
class Issue:
    path: str       # path relative to the scanned root, "/" separated
    rule: str       # short machine name
    detail: str
    fixable: bool   # True when rename_suggestion() gives a safe new name for this component


def utf16_len(s: str) -> int:
    return len(s.encode("utf-16-le")) // 2


def component_issues(name: str):
    """Yield (rule, detail, fixable) for one path component."""
    if name in ("", ".", ".."):
        return
    bad = sorted({c for c in name if c in ILLEGAL})
    if bad:
        yield "illegal-char", "contains " + " ".join(bad), True
    ctrl = [c for c in name if ord(c) < 32]
    if ctrl:
        yield "control-char", "contains a control character", True
    stem = name.split(".", 1)[0].rstrip(" ")
    if stem.upper() in RESERVED:
        yield "reserved-name", f"{stem.upper()} is a reserved device name on Windows, even with an extension", True
    if name.endswith(".") or name.endswith(" "):
        yield "trailing-dot-space", "Windows drops a trailing dot or space, so this name changes or cannot be opened", True
    if name.startswith(" "):
        yield "leading-space", "a leading space is easy to lose and breaks some tools", True
    if utf16_len(name) > MAX_COMPONENT:
        yield "name-too-long", f"{utf16_len(name)} characters, the limit is {MAX_COMPONENT}", False


def rename_suggestion(name: str) -> str:
    """A safe replacement name for one component. Deterministic, never empty."""
    out = "".join("_" if (c in ILLEGAL or ord(c) < 32) else c for c in name)
    out = out.rstrip(" .") or "_"
    out = out.lstrip(" ") or "_"
    stem, dot, ext = out.partition(".")
    if stem.rstrip(" ").upper() in RESERVED:
        out = stem + "_" + dot + ext
    return out


def fold_key(name: str) -> str:
    """What Windows and default macOS volumes treat as 'the same name'."""
    return unicodedata.normalize("NFC", name).casefold()


def path_issues(rel_path: str, root_len: int):
    """Issues for one relative path (components separated by '/'). root_len is the length of the root folder path in UTF-16 units."""
    parts = rel_path.split("/")
    for p in parts:
        for rule, detail, fixable in component_issues(p):
            yield Issue(rel_path, rule, f"'{p}': {detail}", fixable)
    full = root_len + 1 + utf16_len(rel_path)
    if full >= MAX_PATH:
        yield Issue(rel_path, "path-too-long",
                    f"{full} UTF-16 characters with the scan root, Windows classic limit is {MAX_PATH - 1}", False)


def collisions(rel_paths):
    """Names in the same folder that Windows treats as identical. Returns a list of Issue."""
    seen = {}
    out = []
    for p in sorted(rel_paths):
        parent, _, name = p.rpartition("/")
        key = (fold_key(parent), fold_key(name))
        if key in seen and seen[key] != p:
            out.append(Issue(p, "case-collision",
                             f"differs from '{seen[key].rpartition('/')[2]}' only by case or Unicode form; "
                             "one overwrites the other on Windows and default macOS", False))
        else:
            seen.setdefault(key, p)
    return out


def scan_paths(rel_paths, root_len: int = 0):
    """All issues for a list of relative paths."""
    paths = list(rel_paths)
    issues = []
    for p in paths:
        issues.extend(path_issues(p, root_len))
    issues.extend(collisions(paths))
    return issues
