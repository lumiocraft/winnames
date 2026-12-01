# lumio-winnames

Find file names that break on Windows, or break when files move between Windows, Linux and macOS. Report-only by default. Python standard library only, no network, no telemetry.

Typical case: a repo, a backup or a zip made on Linux or macOS will not check out, extract or sync on Windows, and the error message does not tell you which file is the problem.

## What it finds

| Rule | Example | Why it matters |
| --- | --- | --- |
| `reserved-name` | `NUL.txt`, `con`, `COM1.log` | Windows device names, even with an extension |
| `illegal-char` | `notes:final.txt`, `what?.md` | `< > : " | ? *` are not allowed |
| `trailing-dot-space` | `report.`, `draft ` | Windows drops them, so the name changes or cannot be opened |
| `leading-space` | ` x.txt` | Easy to lose, breaks some tools |
| `control-char` | a name with a tab or newline | Not allowed on Windows |
| `case-collision` | `IMG.jpg` and `img.JPG` in one folder | One overwrites the other on Windows and default macOS (also catches Unicode forms such as `e` + accent vs `é`) |
| `name-too-long` | a name over 255 UTF-16 characters | NTFS limit |
| `path-too-long` | a full path of 260 characters or more | The classic Windows limit, counted with the scan root |

## Install

Needs Python 3.9 or newer.

```sh
pip install https://github.com/lumiocraft/lumio-winnames/releases/latest/download/lumio_winnames-0.1.0-py3-none-any.whl
lumio-winnames --help
```

On Windows PowerShell the same `pip install` line works. If `lumio-winnames` is not found, use `python -m lumio_winnames.cli`.

## Use

```sh
lumio-winnames path/to/folder        # report
lumio-winnames path/to/folder --json # machine-readable
lumio-winnames path/to/folder --fix  # print a rename plan, change nothing
lumio-winnames path/to/folder --apply   # rename after you type yes
```

Example (`--fix` on a small test folder):

```text
Scanned 9 items under /tmp/demo/d
  [trailing-dot-space] trailing.
  [reserved-name] NUL.txt
  [illegal-char] notes:final.txt
  [illegal-char] what?.md
  [case-collision] photos/img.JPG
5 problem(s) found.

Rename plan (4 item(s)); nothing is overwritten:
  trailing.  ->  trailing
  NUL.txt  ->  NUL_.txt
  notes:final.txt  ->  notes_final.txt
  what?.md  ->  what_.md
```

Exit codes: 0 no problems, 1 problems found (or a cancelled `--apply`), 2 usage error such as a missing folder.

## Safety

- Scanning only reads names. Symlinks are listed, never followed.
- `--fix` changes nothing.
- `--apply` shows the full plan and asks you to type `yes` (`--yes` skips the question). It never overwrites: if the new name already exists it picks `name_2`, or skips the item if that is taken too.
- Only mechanical fixes are renamed: illegal characters become `_`, trailing dots and spaces are removed, a reserved name gets an `_`. Case collisions, names that are too long and paths that are too long need your decision, so they are reported and never renamed.
- Renaming changes what other files may refer to (imports, links, build scripts). It does not update those references. Check into version control first.

## Honest limits

- The rules are Windows' documented naming rules, applied statically. They are tested on Linux and macOS and on a GitHub Windows CI runner. They have not been tried on a personal Windows machine by the author.
- On Windows itself the problem names mostly cannot exist on disk (Windows refuses to create them), so there the tool is most useful on a mounted Linux/macOS volume, a WSL path or an extracted archive. Tests that create such names are skipped on Windows.
- Windows 10 and 11 can lift the 260-character limit with the long-paths setting, but many programs still ignore it, so the tool reports the classic limit.
- Names it does not check: file content, permissions, filesystem-specific rules for FAT/exFAT volumes, and alternate data streams.
- It scans one folder tree. It does not look inside archives.

## Development

```sh
pip install -e .
python -m unittest discover -s tests -v
```

MIT licensed.
