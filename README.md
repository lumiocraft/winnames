# winnames

[![CI](https://github.com/lumiocraft/winnames/actions/workflows/ci.yml/badge.svg)](https://github.com/lumiocraft/winnames/actions/workflows/ci.yml) [![Release](https://img.shields.io/github/v/release/lumiocraft/winnames?color=555555)](https://github.com/lumiocraft/winnames/releases/latest) [![License: MIT](https://img.shields.io/badge/license-MIT-2ea44f.svg)](LICENSE) ![Python 3.9+](https://img.shields.io/badge/python-3.9%2B-2ea44f)

Find file names that break on Windows, or break when files move between Windows, Linux and macOS. Report-only by default. Python standard library only, no network, no telemetry.

Typical case: a repo, a backup or a zip made on Linux or macOS will not check out, extract or sync on Windows, and the error message does not tell you which file is the problem.

## How it works, step by step

**1. The problem.** A folder made on Linux or macOS. These names will not check out, extract or sync on Windows.

![A folder with names Windows cannot use](docs/1-problem.png)

**2. Run `winnames . --apply`.** It reports every problem, prints a rename plan, and waits for you to type `yes`. Nothing is overwritten.

![Report, rename plan and confirmation](docs/2-apply.png)

**3. The result.** Four names were fixed mechanically. The case collision between `IMG.jpg` and `img.JPG` needs your decision, so it is reported and left alone. The exit code stays 1 until you resolve it.

![Re-run after the fix: only the case collision is left](docs/3-result.png)

## What it finds

| Rule | Example | Why it matters |
| --- | --- | --- |
| `reserved-name` | `NUL.txt`, `con`, `COM1.log` | Windows device names, even with an extension |
| `illegal-char` | `notes:final.txt`, `what?.md`, `a\b` | `< > : " \| ? * \` are not allowed (`\` and `/` are separators on Windows; `/` cannot appear in a name on Linux/macOS anyway) |
| `trailing-dot-space` | `report.`, `draft ` | Windows drops them, so the name changes or cannot be opened |
| `leading-space` | ` x.txt` | Easy to lose, breaks some tools |
| `control-char` | a name with a tab or newline | Not allowed on Windows |
| `case-collision` | `IMG.jpg` and `img.JPG` in one folder | One overwrites the other on Windows and default macOS (also catches Unicode forms such as `e` + accent vs `é`) |
| `name-too-long` | a name over 255 UTF-16 characters | NTFS limit |
| `path-too-long` | a full path of 260 UTF-16 characters or more | The classic Windows limit, counted with the scan root |

## Install

Needs Python 3.9 or newer.

```sh
pip install https://github.com/lumiocraft/winnames/releases/latest/download/winnames-0.1.1-py3-none-any.whl
winnames --help
```

On Windows PowerShell the same `pip install` line works. If `winnames` is not found, use `python -m winnames`. There is no single-file download: it is a wheel only.

## Use

```sh
winnames path/to/folder        # report
winnames path/to/folder --json # one JSON document: issues, unreadable folders, rename plan and results
winnames path/to/folder --fix  # print a rename plan, change nothing
winnames path/to/folder --apply   # rename after you type yes
```

Example (`--fix` on a small test folder, output from a real run):

```text
Scanned 10 items under /tmp/demo/d
  [illegal-char] back\slash.txt
      'back\slash.txt': contains \
  [trailing-dot-space] trailing.
      'trailing.': Windows drops a trailing dot or space, so this name changes or cannot be opened
  [reserved-name] NUL.txt
      'NUL.txt': NUL is a reserved device name on Windows, even with an extension
  [illegal-char] notes:final.txt
      'notes:final.txt': contains :
  [illegal-char] what?.md
      'what?.md': contains ?
  [case-collision] photos/img.JPG
      differs from 'IMG.jpg' only by case or Unicode form; one overwrites the other on Windows and default macOS
6 problem(s) found.

Rename plan (5 item(s)); nothing is overwritten:
  back\slash.txt  ->  back_slash.txt
  trailing.  ->  trailing
  NUL.txt  ->  NUL_.txt
  notes:final.txt  ->  notes_final.txt
  what?.md  ->  what_.md
```

Exit codes: 0 nothing found and every folder was read; 1 problems found, a folder could not be read (the scan is incomplete), a rename failed, or `--apply` was cancelled; 2 usage error such as a missing folder. After a successful `--apply` the exit code still reflects the scan before renaming, so run it again to confirm a clean result.

## Safety

- Scanning only reads names. Symlinks are listed, never followed. A folder that cannot be read is reported on stderr and makes the exit code 1, so a partial scan is never shown as clean.
- `--fix` changes nothing.
- `--apply` shows the full plan and asks you to type `yes` (`--yes` skips the question). It never overwrites: if the new name is taken it adds `_2`, `_3` and so on until the name is free. If a rename fails (for example a read-only folder) it reports that item, keeps going, prints how many were renamed, and exits 1. With `--json`, `--apply` needs `--yes` because there is no prompt.
- Only mechanical fixes are renamed: illegal characters become `_`, trailing dots and spaces are removed, a reserved name gets an `_`. Case collisions, names that are too long and paths that are too long need your decision, so they are reported and never renamed.
- Renaming changes what other files may refer to (imports, links, build scripts). It does not update those references. Check into version control first.

## Honest limits

- The rules are Windows' documented naming rules, applied statically. They are tested in CI on Linux, macOS and Windows runners (GitHub Actions, Python 3.9 and 3.13). They have not been tried on a personal Windows machine by the author.
- On Windows itself the problem names mostly cannot exist on disk (Windows refuses to create them), so there the tool is most useful on a mounted Linux/macOS volume, a WSL path or an extracted archive. Tests that create such names are skipped on Windows.
- Windows 10 and 11 can lift the 260-character limit with the long-paths setting, but many programs still ignore it, so the tool reports the classic limit.
- Names it does not check: file content, permissions, filesystem-specific rules for FAT/exFAT volumes, and alternate data streams.
- It scans one folder tree. It does not look inside archives.
- Path length uses UTF-16 units and the absolute path of the scan root as given; a folder that is later moved elsewhere has a different length.

## Development

```sh
pip install -e .
python -m unittest discover -s tests -v
```

MIT licensed.

---

Made by Lumiocraft - https://github.com/lumiocraft
