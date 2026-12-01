# Changelog

## 0.1.1

- `--apply` no longer stops with a traceback on the first failed rename: failures are reported per item, a summary is always printed, exit code 1.
- Folders that cannot be read are reported and force exit code 1, so a partial scan is never "clean".
- Backslash is now flagged as an illegal character.
- `--json` prints exactly one JSON document, including the rename plan and results.
- Path length is counted in UTF-16 units; parent folders are compared with the same Unicode and case folding as names.
- `python -m lumio_winnames` added and its exit codes tested as a subprocess. No single-file download is shipped.

## 0.1.0

- First release: scan a folder for Windows-unsafe names, rename plan with --fix, confirmed renames with --apply.
