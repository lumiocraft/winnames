# Importers

`classload import <har|curl|openapi|postman> <input>` turns existing material into a test file. Nothing is sent. The code is in `internal/importer`.

| Format | Input | What you get |
| --- | --- | --- |
| har | browser or recorder HAR | one step per request, think times from the recorded gaps, status checks from recorded 2xx responses |
| curl | one or more curl commands (bash quoting) | one step per command |
| openapi | OpenAPI 3.x or Swagger 2.0, JSON or YAML | one step per operation, generated example data |
| postman | collection v2.0 or v2.1 (+ optional environment file) | one step per request, folders kept in the step name |

## Safety rules (tested)

- `duoforge.online` and its subdomains are refused in every importer, in a base URL argument and in the recorder.
- A source origin becomes `target.base_url` only when it is loopback. Otherwise it stays empty, with a note. A base URL passed by the caller is used as given.
- `safety.i_own_this` and `safety.host` are never filled in.
- Credentials (Authorization, API keys, passwords and tokens in headers, JSON or form bodies and query strings, Postman auth blocks and secret-looking variables) become `{{NAME}}` placeholders. Cookies are dropped. Real values are never written. Set the placeholders in the environment.
- Unsupported things are refused or reported, never half-read: multipart bodies, file bodies, WebSockets in a HAR, Postman scripts, dynamic variables, OAuth flows, remote `$ref`, Postman collection v1, the "Copy as cURL (cmd)" caret style, Postman environment files given as a collection.

## Correlation

Values a request sends that an earlier response produced (JSON fields, hidden inputs, csrf meta tags) are reported as suggestions. With the `Correlate` option they are applied: an `extract` is added to the earlier step and `{{var}}` replaces the value. Only exact matches of at least 6 characters that look dynamic are used.

## Recorder

`NewRecorder` is a reverse proxy that listens on a loopback address only, forwards to one origin, never follows redirects and writes a HAR. A non-local target needs its host:port repeated as confirmation. Authorization and cookie values are redacted in the HAR it writes, which means correlation through those headers is not possible on a recorded file. Bodies are kept, so treat the HAR as sensitive; the importer redacts credential fields when it reads it.

## Limits

- An OpenAPI file describes an API, not a journey. Order and example data are generated.
- Placeholder syntax is `{{NAME}}`. A source body that already contains `{{` or `${NAME}` text is not distinguished from a placeholder.
- Duplicate headers are joined with a comma.

## Commands

```
classload import <har|curl|openapi|postman> <input|-> [--base-url u] [--out f] [--force] [--correlate] ...
classload record --target <origin> --out session.har [--listen 127.0.0.1:8899] [--yes host:port] [--duration 5m]
```

Notes go to stderr and to the top of the file. Exit 4 means refused by safety (excluded host, non-loopback listen address, unconfirmed remote target). Imported credentials are empty `vars`. `run` and `plan` fill them from environment variables of the same name and stop with exit 2 if one a request uses is still empty.
