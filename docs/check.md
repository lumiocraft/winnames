# classload check

Security and resilience checks for a target **you own**. Deterministic, read-mostly, no exploitation.
Status: L0, L1 and the L2 slow-connection checks are built and tested (`internal/check`, 47 checks, runner, reports, `classload check`, `--smart`/`--ai` assist). `res.overload.degrade` (the load ramp) is not in this build and is reported as not implemented.
Tests run every check against a deliberately vulnerable server and a hardened twin in `internal/check/testsrv`, separate from the mock.

## 1. Purpose and how it differs from Strix

Strix (github.com/usestrix/strix, Apache-2.0, docs.strix.ai) is an LLM-agent pentest tool: it needs Docker and an LLM key and tries exploit proofs of concept (IDOR, injection, SSRF, XSS, business logic). classload check is the opposite trade:

| | Strix | classload check |
|---|---|---|
| Method | LLM agents explore and exploit | fixed catalog, same input gives same findings |
| Needs | Docker, LLM key | the single binary; AI is optional |
| Output | proof-of-concept exploits | evidence of a weakness plus fix advice |
| Risk to target | can modify or break data | no payloads, no writes, request budget |
| Scope guard | prompt-level | same ownership gate, allowlist and caps as load runs |

It covers the config-level findings that scanners such as MDN HTTP Observatory and OWASP Secure Headers report, plus the resilience checks load tools can do safely (OWASP WSTG weak lock-out, API rate limiting and resource consumption). It does not replace a pentest. Business-logic, authorisation and injection flaws need a human or a dedicated tool.

## 2. Gate (same as load runs)

1. Local or mock target: allowed.
2. Any other target: needs ownership confirmation (typed host) and an allowlist entry. No default config for any real site.
3. `duoforge.online` and anything on the safety blocklist: refused, exit 4, forever.
4. Hard caps stay in force; a check run adds its own request budget on top. The default budget is the sum of the request bounds of the selected checks plus 6 (shared page fetches), printed by `--dry-run`, with a hard ceiling of 500. A check that would pass the budget is skipped and listed. Request bytes are capped separately (default 16 MiB).

## 3. Levels

- **L0 passive**: 1 to 5 ordinary GET/HEAD requests and one TLS handshake per protocol version.
- **L1 light active** (default): fixed small probes: OPTIONS, TRACE, one malformed request, a fixed list of well-known paths, CORS Origin variants, one redirect probe. Every check has a fixed request bound in the catalog; the run budget is their sum.
- **L2 resilience**: slow header/body connections and a per-client connection-limit probe. Needs `--resilience` plus the typed `--resilience-confirm <host>` (the exact target host name, typed again), and runs inside the same gate, pinned address, budget and run deadline as every other level. `res.overload.degrade` (the load ramp) is not in this build.

## 4. Checks (47)

Generated from `internal/check/catalog.go` (the catalog is the source of truth; a test keeps IDs unique and every row complete).

| ID | Level | Severity | Reqs | Needs | Observes | Fix | Ref |
|---|---|---|---|---|---|---|---|
| `hdr.hsts.missing` | L0 | medium | 1 | - | HTTPS response without a Strict-Transport-Security header | Send Strict-Transport-Security: max-age=31536000; includeSubDomains once every subdomain serves HTTPS. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Strict-Transport-Security |
| `hdr.hsts.weak` | L0 | low | 0 | - | max-age below 15552000 (180 days) | Raise max-age to at least 15552000, ideally 31536000. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Strict-Transport-Security |
| `hdr.csp.missing` | L0 | medium | 0 | - | HTML response without a Content-Security-Policy header | Start with default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self' and loosen only what the page needs. | https://developer.mozilla.org/en-US/docs/Web/HTTP/CSP |
| `hdr.csp.unsafe` | L0 | medium | 0 | - | script-src or default-src contains 'unsafe-inline', 'unsafe-eval', a bare * or http: | Use nonces or hashes instead of 'unsafe-inline', drop 'unsafe-eval', list exact origins. | https://developer.mozilla.org/en-US/docs/Web/HTTP/CSP |
| `hdr.nosniff.missing` | L0 | low | 0 | - | header absent or not nosniff | Send X-Content-Type-Options: nosniff on all responses. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/X-Content-Type-Options |
| `hdr.framing.missing` | L0 | medium | 0 | - | neither X-Frame-Options nor CSP frame-ancestors on an HTML response | Send Content-Security-Policy: frame-ancestors 'self' (and X-Frame-Options: SAMEORIGIN for old browsers). | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/X-Frame-Options |
| `hdr.referrer.missing` | L0 | low | 0 | - | header absent | Send Referrer-Policy: strict-origin-when-cross-origin or stricter. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Referrer-Policy |
| `hdr.permissions.missing` | L0 | info | 0 | - | header absent | Send a Permissions-Policy that turns off camera, microphone and geolocation unless the site uses them. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Permissions-Policy |
| `hdr.banner.version` | L0 | low | 0 | - | Server, X-Powered-By, X-AspNet-Version or similar carries a product with a version number | Remove the version (server_tokens off; ServerTokens Prod; remove X-Powered-By). | https://owasp.org/www-project-secure-headers/ |
| `hdr.cache.sensitive` | L0 | low | 0 | paths that need login (Inputs.Paths) | a page that sets a session cookie or is listed as sensitive lacks Cache-Control: no-store | Send Cache-Control: no-store on authenticated and personal pages. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Cache-Control |
| `cookie.secure.missing` | L0 | medium | 0 | - | Set-Cookie lacks the Secure attribute | Add Secure so the cookie never travels over plain HTTP. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#restrict_access_to_cookies |
| `cookie.httponly.missing` | L0 | medium | 0 | - | cookie that looks like a session (name contains sess, sid, auth, token, jwt) lacks HttpOnly | Add HttpOnly to session and auth cookies. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#restrict_access_to_cookies |
| `cookie.samesite.missing` | L0 | low | 0 | - | Set-Cookie has no SameSite, or SameSite=None without Secure | Set SameSite=Lax (or Strict). Use None only with Secure and a real cross-site need. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Set-Cookie#samesitesamesite-value |
| `cookie.prefix.unused` | L0 | info | 0 | - | session cookie name lacks __Host- or __Secure- | Name session cookies __Host-<name> with Secure, Path=/ and no Domain. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#cookie_prefixes |
| `cookie.domain.broad` | L0 | low | 0 | - | Domain attribute set, so sibling subdomains receive the cookie | Drop the Domain attribute so the cookie stays on the exact host. | https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#define_where_cookies_are_sent |
| `tls.version.legacy` | L0 | high | 2 | - | a handshake with maximum version TLS 1.1 succeeds | Allow TLS 1.2 and 1.3 only. | https://datatracker.ietf.org/doc/html/rfc8996 |
| `tls.version.no13` | L0 | low | 1 | - | a handshake restricted to TLS 1.3 fails | Enable TLS 1.3. | https://datatracker.ietf.org/doc/html/rfc8446 |
| `tls.cipher.weak` | L0 | medium | 4 | - | a handshake offering only CBC, 3DES or RSA-key-exchange suites from Go's tls.InsecureCipherSuites list succeeds | Prefer ECDHE with AES-GCM or ChaCha20-Poly1305; remove CBC, 3DES and static RSA key exchange. | https://ssl-config.mozilla.org/ |
| `tls.cert.expiry` | L0 | high | 1 | - | leaf certificate not valid now (High) or expires within 30 days (Medium) | Renew the certificate and automate renewal (ACME). | https://letsencrypt.org/docs/ |
| `tls.cert.untrusted` | L0 | high | 1 | - | verification against the system roots fails: self-signed, missing intermediate or name mismatch | Serve the full chain and a certificate that lists the host name. | https://developer.mozilla.org/en-US/docs/Web/Security/Transport_Layer_Security |
| `tls.cert.weakkey` | L0 | medium | 0 | - | RSA key under 2048 bits, or a SHA-1 or MD5 signature | Use RSA 2048+ or ECDSA P-256 with a SHA-256 signature. | https://ssl-config.mozilla.org/ |
| `tls.redirect.http` | L1 | medium | 1 | - | GET on port 80 of the same host returns content instead of a redirect to https | Redirect all HTTP to HTTPS with 301 or 308. | https://developer.mozilla.org/en-US/docs/Web/Security/Transport_Layer_Security |
| `tls.alpn.noh2` | L0 | info | 1 | - | ALPN negotiation does not return h2 | Enable HTTP/2 on the TLS listener. | https://datatracker.ietf.org/doc/html/rfc9113 |
| `cors.reflect.credentials` | L1 | high | 3 | - | Origin: https://classload-check.invalid is echoed in Access-Control-Allow-Origin with Access-Control-Allow-Credentials: true | Allow only an explicit list of origins; never reflect the request Origin with credentials. | https://portswigger.net/web-security/cors |
| `cors.wildcard.credentials` | L1 | medium | 1 | - | Access-Control-Allow-Origin: * on a response that also sets a cookie or needs Authorization | Use an explicit origin list for authenticated endpoints. | https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS |
| `cors.null.origin` | L1 | medium | 1 | - | Access-Control-Allow-Origin: null returned for Origin: null | Never allow the null origin. | https://portswigger.net/web-security/cors |
| `cors.origin.match.loose` | L1 | medium | 2 | - | https://<target-host>.classload-check.invalid and https://x<target-host> are accepted | Compare the full origin against an exact allowlist. | https://portswigger.net/web-security/cors |
| `cors.preflight.open` | L1 | low | 1 | - | OPTIONS preflight returns Access-Control-Allow-Methods or -Headers as * or lists DELETE/PUT for an origin that should not have them | List only the methods and headers the front end needs. | https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS |
| `cors.vary.missing` | L1 | low | 0 | - | Access-Control-Allow-Origin differs by request Origin but Vary lacks Origin, so a cache can serve the wrong answer | Add Vary: Origin. | https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS#origin |
| `err.stacktrace` | L1 | medium | 3 | - | a 404 path, an unsupported method and (if configured) a malformed JSON body return text matching trace, panic, 'at <file>:<line>', a drive path or a framework debug page | Turn debug mode off in production and return a generic error body; log details server side. | https://owasp.org/www-community/Improper_Error_Handling |
| `err.sql.text` | L1 | medium | 0 | - | error bodies already fetched contain a database engine name with error words (e.g. 'SQLSTATE', 'ORA-', 'syntax error at or near') | Catch database errors and return a generic message. | https://owasp.org/www-community/Improper_Error_Handling |
| `exp.files.well-known` | L1 | high | 20 | - | GET on a fixed list of 20 paths (/.git/HEAD, /.env, /.DS_Store, /server-status, /actuator/env, /debug/pprof/, /phpinfo.php, /backup.zip, /config.json and similar) returns 200 with matching content | Block the path at the web server, remove the file from the web root, and rotate any secret that was exposed. | https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/ |
| `exp.dirlist` | L0 | medium | 0 | - | a response body looks like an auto-index ('Index of /') | Disable autoindex. | https://cwe.mitre.org/data/definitions/548.html |
| `exp.trace.enabled` | L1 | low | 1 | - | a TRACE request returns 200 and echoes the request | Disable TRACE (TraceEnable off; limit_except). | https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/06-Test_HTTP_Methods |
| `exp.methods.options` | L1 | info | 1 | - | Allow header lists PUT, DELETE or PATCH on a page that should be read-only | Restrict methods per route. Classload never sends PUT or DELETE. | https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/06-Test_HTTP_Methods |
| `hdr.ratelimit.missing` | L0 | info | 0 | - | none of the responses already fetched carries RateLimit, X-RateLimit-* or Retry-After, so throttling is not advertised | Send RateLimit-Limit/RateLimit-Remaining (draft RFC) or X-RateLimit-* headers, and 429 with Retry-After when limiting. | https://datatracker.ietf.org/doc/draft-ietf-httpapi-ratelimit-headers/ |
| `exp.robots.sanity` | L0 | low | 4 | - | GET /robots.txt; up to 3 same-host Sitemap references are fetched and must answer 200 with XML, and Disallow entries naming sensitive-looking paths (/admin, /backup, /internal) are flagged | Keep sitemap URLs in robots.txt working. Never rely on Disallow to hide anything: remove sensitive paths from robots.txt and protect them with authentication. | https://developers.google.com/search/docs/crawling-indexing/robots/robots_txt |
| `redir.open` | L1 | medium | 6 | redirect endpoints (Inputs.RedirectURLs) and parameter name | setting the redirect parameter to https://classload-check.invalid, //classload-check.invalid or /\classload-check.invalid makes Location point there | Allow only relative paths or an exact allowlist of destinations. | https://cheatsheetseries.owasp.org/cheatsheets/Unvalidated_Redirects_and_Forwards_Cheat_Sheet.html |
| `auth.ratelimit.none` | L1 | medium | 30 | an endpoint (Inputs.APIPath) | 30 requests in a short burst to one endpoint all succeed with no 429, no Retry-After and no X-RateLimit headers | Add per-client and per-endpoint rate limits that return 429 with Retry-After. | https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/10-Business_Logic_Testing/ |
| `auth.lockout.none` | L1 | medium | 12 | login URL, form and a test account the owner created for this | 12 wrong-password attempts for the named test user (one fixed wrong string, never a list) are all answered the same way, with no delay, lock, captcha challenge or 429 | Throttle or lock after about 5 failures per account and per source, with exponential delay. | https://wstg.owasp.org/latest/08-Authentication/03-Testing_for_Weak_Lock_Out_Mechanism |
| `auth.enum.response` | L1 | low | 4 | login URL, test user | a wrong password for the test user and a wrong password for a made-up user give different status or body (2 samples each) | Return the same message and similar timing for both cases. | https://wstg.owasp.org/latest/04-Authentication_Testing/03-Testing_for_Account_Enumeration_and_Guessable_User_Account |
| `res.slowheaders` | L2 | medium | 30 | - | 30 connections send request headers a byte every 2 seconds. Pass: the server closes them (408, 400 or reset) within its header timeout, and a normal probe keeps answering inside 2x its baseline latency. | Set read-header and idle timeouts (nginx client_header_timeout, Go ReadHeaderTimeout, Apache mod_reqtimeout) and a per-IP connection limit. | https://owasp.org/www-community/attacks/Slowloris |
| `res.slowbody` | L2 | medium | 30 | - | 30 POSTs to a named endpoint announce a body and send it at 1 byte per 2 seconds. Pass: the server times out the body read. | Set body read timeouts and size limits (client_body_timeout, ReadTimeout, mod_reqtimeout). | https://owasp.org/www-community/attacks/Slow_Read |
| `res.headerlimit` | L1 | low | 4 | - | headers of 8 KiB, 16 KiB, 64 KiB and 100 headers are answered with 431 or 400. A 5xx, a hang or a reset is reported. | Set explicit header size limits (large_client_header_buffers, MaxHeaderBytes) that return 431. | https://datatracker.ietf.org/doc/html/rfc6585#section-5 |
| `res.bodylimit` | L1 | low | 3 | a POST endpoint (Inputs.APIPath) | bodies of 256 KiB, 2 MiB and 8 MiB to the named endpoint. Pass: 413 or 400 for the 8 MiB body, not 2xx, a 5xx or a hang. | Set a maximum body size (client_max_body_size, MaxBytesReader). | https://datatracker.ietf.org/doc/html/rfc9110#name-413-content-too-large |
| `res.overload.degrade` | L2 | medium | 0 | an endpoint (Inputs.APIPath) | a ramp up to ResilienceConfig.OverloadMaxRPS. Pass: the target answers excess load with fast 429/503 (rejections under 100 ms at p95), not timeouts or resets, 5xx bodies leak nothing, and p95 recovers to 1.5x baseline within RecoveryWindow after the ramp stops. | Add load shedding or a bounded queue, return 503 with Retry-After, and set upstream timeouts. | https://sre.google/sre-book/handling-overload/ |
| `res.connlimit` | L2 | info | 100 | - | opens up to 100 idle keep-alive connections from one source and checks if the server refuses or reaps them | Cap connections per IP and set keep-alive and idle timeouts. | https://nginx.org/en/docs/http/ngx_http_limit_conn_module.html |

## 5. Never done

1. No injection payloads (SQL, NoSQL, command, template, XSS, XXE, path traversal strings).
2. No password, username or path wordlists. The only credentials are one named test account the owner provides.
3. No attempts to bypass authentication, authorisation or rate limits (no header spoofing such as X-Forwarded-For).
4. No exploitation, shell, file write, data extraction or proof-of-concept payloads. Findings are evidence of a weakness, not a break-in.
5. No DELETE, PUT or PATCH requests. POST only to the endpoint the owner names, with a harmless fixed body.
6. No requests to any host other than the checked target, its allowlisted hosts and the reserved .invalid names used as inert redirect and CORS probes. Redirects are not followed to unlisted hosts.
7. No port scanning, no subdomain discovery, no scanning of other IPs.
8. No traffic beyond the budget and the safety caps. Resilience (L2) checks need `--resilience` and the typed `--resilience-confirm <host>`; without them the run is refused before anything is sent.
9. Never duoforge.online or any host on the safety blocklist.
10. No required LLM, no paid API, no telemetry: every check is deterministic. The optional AI layer (docs/check.md section 8) never contacts the target and never executes anything.

## 6. CLI and output

```
classload check <url> [--level L0|L1] [--fail-on info|low|medium|high|critical] [--dry-run]
                      [--only ID|prefix|category]... [--skip ...]... [--max-requests N, ceiling 500]
                      [--path P]... [--api-path P] [--login-url P --login-field k=v... --test-user U]
                      [--redirect-url P]... [--redirect-key next] [--http-url URL] [--ca-file pem]
                      [--format json,html,junit,sarif] [--out dir] [--quiet]
                      [--smart] [--ai] [--ai-model provider=name]... [--ai-show]
                      [--agent] [--ai-agent-steps N]
                      [--resilience --resilience-confirm host] [--res-conns N] [--res-hold T]
                      [--i-own-this --yes host:port --allow host]   (any non-local target)
```

Login field values may use `{user}` and `{password}`. Only a fixed wrong password is ever sent, never a list. `--ca-file` trusts your private CA for this run only.

- `--dry-run` prints every check with its level, severity and request upper bound, and sends nothing.
- Exit codes: 0 clean, 1 aborted, 2 usage, 3 reserved (nothing uses it now), 4 refused by safety (including L2 without the typed confirmation), 5 internal, **6 findings at or above `--fail-on`** (new, CI friendly).
- JSON is the source. HTML is a section of the existing report (RunDoc). JUnit: one test per check. SARIF: for code-scanning upload.
- Findings carry id, severity, confidence (confirmed / likely / possible), URL, redacted evidence, fix advice, reference, CWE.
- Evidence passes through safety redaction (cookies, tokens, Authorization, set-cookie values) and is truncated.

## 6a. Severity colours in the report

By function: critical and high use the report's red, medium amber, low neutral grey, info plain text. No gradients. (Palette follows the dashboard rules: no blue, purple, teal, indigo or navy.)

## 7. Safety critic must review

Cross-cutting points:

1. Redirect and CORS probes use reserved `.invalid` names only, and no redirect is followed to an unlisted host.
2. The fixed well-known path list (no wordlists) and the "no other hosts, no port or subdomain scanning" rule.
3. Lock-out test: one named test account the owner supplies, a fixed small attempt count, wrong password only, never a real user. Confirm it cannot lock a real account and that the attempt count is capped.
4. Slow-connection checks (L2): connection count, hold time and byte rate are inside safety caps; the run always stops on the abort path.
5. Bandwidth: response body read is size-limited so a large page cannot become a download load.
6. Evidence redaction: nothing secret reaches JSON, HTML, JUnit, SARIF or logs.
7. Budget enforcement sits on top of safety caps and is enforced in one place, before the request is sent, not per check.
8. **Known gap**: the blocklist compares host names, not resolved IPs. A hostname owned by someone else that resolves to a blocked or non-owned IP passes the name check. Resolve and re-check before dialling, and pin the dialled IP (DNS rebinding).
9. Test coverage: every excluded item in section 5 needs a test that fails if a check ever sends a mutating method, a payload string or a request to an unlisted host.

Where it is enforced (code to review): `internal/check/run.go`
- `send` is the only HTTP door and `handshake` (checks_tls.go) the only TLS door. Both call `safety.AllowedRequestHost`, then `spend` (the one budget: requests and bytes), before any byte leaves.
- Dial control is `safety.DialControlFor(decision, options)`, checked on the resolved IP at connect time (this closes the name-only gap for the blocklist). On top of that each host is resolved once and the first address is pinned for the whole run (`run.dial`), so a DNS answer that changes mid-run cannot redirect later probes. The transport has no proxy, HTTP/1.1 only, no keep-alive, and `CheckRedirect` never follows.
- Only GET, HEAD, OPTIONS, TRACE are free; POST needs a URL equal to `--api-path` or `--login-url`; everything else is refused before the budget is spent.
- **Review point:** the TLS probe handshake sets `InsecureSkipVerify` so a bad certificate can still be read; the certificate is then verified by hand in `certUntrusted`. HTTP probes always verify. Confirm no HTTP request can use the probe config.
- Evidence goes through `safety.RedactText` and `RedactURL` in `find`; cookie values and file contents are never put in evidence (tests assert this).
- `exp.files.well-known` reports a hit only with a content signature, and reports the path only.

Per-check safety reasoning (from the catalog):

- `hdr.hsts.missing` (L0): One ordinary GET.
- `hdr.hsts.weak` (L0): Reads the response already fetched.
- `hdr.csp.missing` (L0): Reads the response already fetched.
- `hdr.csp.unsafe` (L0): Reads the response already fetched.
- `hdr.nosniff.missing` (L0): Reads the response already fetched.
- `hdr.framing.missing` (L0): Reads the response already fetched.
- `hdr.referrer.missing` (L0): Reads the response already fetched.
- `hdr.permissions.missing` (L0): Reads the response already fetched.
- `hdr.banner.version` (L0): Reads the response already fetched.
- `hdr.cache.sensitive` (L0): Reads the response already fetched.
- `cookie.secure.missing` (L0): Reads the response already fetched.
- `cookie.httponly.missing` (L0): Reads the response already fetched.
- `cookie.samesite.missing` (L0): Reads the response already fetched.
- `cookie.prefix.unused` (L0): Reads the response already fetched.
- `cookie.domain.broad` (L0): Reads the response already fetched.
- `tls.version.legacy` (L0): Two TLS handshakes, no application data.
- `tls.version.no13` (L0): One TLS handshake.
- `tls.cipher.weak` (L0): A few TLS handshakes. Limit: Go cannot offer SSLv3 or RC4, so those are not tested and the report says so.
- `tls.cert.expiry` (L0): One TLS handshake.
- `tls.cert.untrusted` (L0): One TLS handshake. Skipped for local mock targets that use a test certificate (reported as info).
- `tls.cert.weakkey` (L0): Reads the certificate already received.
- `tls.redirect.http` (L1): One GET to the owned host; the redirect is not followed.
- `tls.alpn.noh2` (L0): One TLS handshake.
- `cors.reflect.credentials` (L1): Plain requests carrying a made-up .invalid Origin. No third-party host is contacted.
- `cors.wildcard.credentials` (L1): Reads one response.
- `cors.null.origin` (L1): One request with Origin: null.
- `cors.origin.match.loose` (L1): Two requests with made-up .invalid origins.
- `cors.preflight.open` (L1): One OPTIONS request.
- `cors.vary.missing` (L1): Uses responses already fetched.
- `err.stacktrace` (L1): Three ordinary error-provoking requests, no payloads that attack anything.
- `err.sql.text` (L1): Reads bodies already fetched; sends no SQL.
- `exp.files.well-known` (L1): A fixed list, not a wordlist; GET only; at most 4 KiB read; the evidence is redacted and secrets in it are masked before the report.
- `exp.dirlist` (L0): Reads bodies already fetched.
- `exp.trace.enabled` (L1): One TRACE request, which only echoes.
- `exp.methods.options` (L1): One OPTIONS request.
- `redir.open` (L1): The client does not follow redirects and the target is a reserved .invalid name, so no third party is contacted.
- `auth.ratelimit.none` (L1): 30 sequential requests, far below every default cap.
- `auth.lockout.none` (L1): Runs only with an explicit test user; 12 attempts; never uses a password list or other accounts; never runs on a non-local target unless the user typed the account.
- `auth.enum.response` (L1): Four login attempts with a made-up user name.
- `res.slowheaders` (L2): At most 30 connections (hard cap 200), 20 s hold, one source, counted against safety MaxVUs, and the run stops when the probe latency passes 10x baseline.
- `res.slowbody` (L2): Same caps as res.slowheaders; the body is a fixed harmless string.
- `res.headerlimit` (L1): Four requests, at most 64 KiB each.
- `res.bodylimit` (L1): Three requests, 10 MiB in total, counted against the run byte budget (default 16 MiB) before they are sent.
- `res.overload.degrade` (L2): Uses the engine under safety caps (default peak 200 req/s, never above MaxRPS), stops at 30% errors with a clear message.
- `res.connlimit` (L2): 100 idle connections, 15 s, counted against MaxVUs.

## 8. Optional AI assist

**Off unless the user passes `--ai` and has set at least one key.** The tool is complete without it.

### 8.1 What AI may do

- Reorder the checks the user already allowed (plan).
- Explain findings in two plain sentences (explain).
- Nothing else. It cannot add or remove a check, change a severity, pick a target, build a request, run a command or call a tool. Providers get text-only requests with no tool or function calling.

### 8.2 Data sent to a provider

Only check IDs, severities and confirmed/likely/possible, and a fixed-format fact (for example `hdr.hsts.missing: absent`). Never target response bodies, headers, cookies, URLs, hostnames or credentials. Opt-in is per run; the first `--ai` run prints what is sent and to whom. This is what stops a hostile target from injecting instructions into a prompt (target text never enters one) and stops target data leaving the owner's machine.

### 8.3 Providers and keys

OpenAI-compatible chat completions, one client (`ai.Compat`) with fixed base URLs, 30 s timeout, redirects off:

| Provider | Env var | Base URL |
|---|---|---|
| Google Gemini | `GEMINI_API_KEY` | https://generativelanguage.googleapis.com/v1beta/openai |
| Groq | A Free plan exists ($0, no payment method named). The rate-limit page table is labelled as the base limits for the Developer plan, so it does **not** state free-plan numbers; for example `openai/gpt-oss-20b` shows 30 RPM, 1K RPD, 8K TPM, 200K TPD, and the free plan may differ. Exact limits are on the account Limits page. 429 includes `retry-after`; `x-ratelimit-*` headers report remaining RPD and TPM. | https://console.groq.com/docs/rate-limits and https://console.groq.com/settings/billing/plans |
| OpenRouter (`:free` models) | `OPENROUTER_API_KEY` | https://openrouter.ai/api/v1 |

Provider order and model names come from config (`ai.providers`), never hard-coded. Keys come only from the environment or the user's own config file outside the repo; the repo, logs, reports and error text never contain them (`ai.Redact` removes exact key values and known key shapes). A rejected key disables that provider for the run.

### 8.4 Rotation and rate-limit awareness

`ai.Router` tries providers in order. On 429 it reads `Retry-After` and puts that provider in cooldown (default 30 s; a daily quota with no hint 6 h) and moves to the next. When every provider is cooling down or missing, it returns `ErrAllExhausted` and the offline fallback runs: catalog order by severity, and the catalog's own fix text. Limits are **not constants in code**: they are config hints only, and the runtime truth is the 429 and the rate-limit headers.

### 8.5 Prompts as data

`prompts.go` holds two fixed system prompts (plan, explain) with a version. Variable input is only catalog IDs and enums inside a `<data>` block. Output is parsed as strict JSON (unknown fields rejected). `ValidatePlan` rejects any ID not in the allowed list and appends any the model dropped. `ValidateExplain` drops notes for unknown IDs, notes over 400 chars, and notes containing URLs, code fences, shell words or script tags. A rejected output means the offline text is used.

### 8.6 AI safety review points

1. Prompts never contain target-controlled text.
2. Validators are the only path from model text to the report; confirm nothing else reads `Response.Text`.
3. No tool calling, no network access for the model, no config written by the model.
4. Keys: grep for logging of requests, env dumps, `--debug` output and panics.
5. Third-party data flow: confirm section 8.2 content is the complete payload.
6. A model cannot raise or lower severity or confidence.
7. Free-tier terms: some providers may use free-tier prompts to improve products (Google says this for unpaid services). Another reason only IDs and enums are sent.

### 8.7 Free-tier limits, verified from official docs on 2 Dec 2026

Free tiers change often. Re-check before relying on any number; the Router does not depend on them.

| Provider | What the official page says | Source |
|---|---|---|
| Gemini API | Limits are per project, measured in RPM, TPM, RPD; RPD resets at midnight Pacific. Free tier exists for free input and output tokens on some models. **Per-model free numbers are not on the page**: it says to read them in Google AI Studio. Preview models are stricter. | https://ai.google.dev/gemini-api/docs/rate-limits and https://ai.google.dev/gemini-api/docs/pricing |
| Groq | Free plan, no payment needed, org-level limits. Per-model free limits in the table include `openai/gpt-oss-20b` and `openai/gpt-oss-120b` at 30 RPM, 1K RPD, 8K TPM, 200K TPD, and `qwen/qwen3.8-27b` at 30 RPM, 1K RPD, 8K TPM, 200K TPD. The page calls it a summary with exceptions; exact limits are in the account. 429 includes `retry-after`; headers `x-ratelimit-*` show remaining RPD and TPM. | https://console.groq.com/docs/rate-limits and https://console.groq.com/settings/billing/plans |
| OpenRouter | Models with ids ending `:free`: 20 requests per minute; 50 requests per day if under 10 credits purchased, 1000 per day at or above. `GET /api/v1/key` reports `free_model_daily_requests`. Reset is 00:00 UTC. Never spends money if only `:free` models are used. | https://openrouter.ai/docs/api-reference/limits |
| Mistral | **No free API.** Free mode has no API usage: chat completion calls fail with HTTP 402 until pay-as-you-go or a paid plan is on. Not usable under zero cost. | https://docs.mistral.ai/deployment/laplateforme/tier/ |
| Cerebras | **Not a permanent free tier.** The page says no renewing no-cost tier; the Free Trial is $5 credit that expires after 30 days and needs a verified payment method. Excluded under zero cost. | https://inference-docs.cerebras.ai/support/rate-limits |

Decision: ship Gemini, Groq and OpenRouter `:free`. Mistral and Cerebras are not offered. Not verified: Gemini per-model free numbers; the exact Groq free-plan numbers; whether the free models listed will still exist (model names are config).

### 8.8 Shipped CLI (`--ai`, `--smart`)

- `--smart` runs the assist loop with the local rule engine only: checks are reordered within the budget, findings get rule notes, and combined-risk chains (at most 5) are added. No key, nothing leaves the machine. Coverage, request count and findings are the same as a plain run; tests assert this byte for byte on the finding set.
- `--ai` adds provider calls on top of the same loop. It needs a key in `GEMINI_API_KEY`, `GROQ_API_KEY` or `OPENROUTER_API_KEY` **and** a model for that provider via `--ai-model provider=name` or `CLASSLOAD_AI_MODEL_<PROVIDER>` (model names are config, never guessed; a provider without a model is skipped with a note). With no usable provider it runs in rules mode and says so on stderr. OpenRouter models must end in `:free` or the provider is refused before any call.
- `--ai-show` prints the exact system and user prompts to stderr before they are sent. Keys are read from the environment only and never printed, logged or placed in flags.
- Every report is honest about the assist: mode, provider names that answered, model call count, rule fallback count, and exactly what was sent. The terminal report prints notes and chains through a control-character and angle-bracket strip; HTML, JUnit and SARIF escape them. Notes are labelled (`AI note` vs `Note`).
- When a model round fails or its output is rejected, stderr says the local rule planner took over for that round.
- The planner's own one-line `why` passes the same text rules (length cap, no markup, no control characters) and is shown only labelled as a generated planner note, never as advice.
- The planner can only order the checks still pending after level, `--only` and `--skip` selection; a skipped or unknown ID rejects its whole plan. The explain pass sees only datum lines (check ID, severity, confidence), never evidence text.
- Only OpenRouter models are cost-enforced (the `:free` rule). Gemini and Groq model names are the user's own configuration: classload does not check their price or quota, so choose a free-tier model yourself.
- Not yet verified: a live call to a real provider (no key in CI). Provider behaviour is tested against local fakes and an httptest server, including 429 failover and key redaction.

### 8.9 Agent loop (`--agent`)

`--agent` adds a bounded verify loop after the assist pass. It works with or without a key: offline it uses the same rule engine, with `--ai` it asks the model to pick probes from a fixed menu.

- The loop runs at most `--ai-agent-steps` rounds (default 3, hard cap 5) and at most 32 probes per run. A round never starts when its worst-case probe count exceeds the remaining request budget; probes reuse the L1 pacing.
- Probes come from a fixed menu of 7 enum IDs (repeat-path, cors-second-origin, cors-null-origin, options-endpoint, trace-second-path, redirect-variant, login-empty-form), each one request, each bound to the finding kinds it may verify. The model can only pick IDs from the menu; an unknown probe or finding ID rejects the whole round and the rule planner takes over.
- Each (probe, finding) pair runs at most once per run, deduplicated across rounds. Probe paths come only from owner inputs (`--path`/`--api-path`), never from discovered robots, sitemaps or redirect targets; every probe goes through the same AllowedRequestHost gate and DNS pin as L1.
- Probes never carry auth headers or cookies; TRACE evidence is a boolean plus status code only. The agent never raises the check level.
- Verdicts are computed in Go from the response: `confirmed` raises confidence to confirmed and appends probe evidence (capped; for `hdr.*` findings the verdict is `reproduced`, since a repeat fetch shows the header is stable, not that it is exploitable); a contradiction only adds `not reproduced by <probe>` to the evidence and never lowers severity or confidence.
- Reports show the verdict per finding (`probe verdict:` line, SARIF `verified` property, JUnit, escaped HTML) and the assist line counts rounds and probes.
- Prompts contain datum lines only: check IDs, severities, confidences and fixed enum facts, plus fixed-enum round history. Nothing else. `--ai-show` prints the exact agent prompts. Keys pass through the router scrubber before any print.

## 9. Implementation order

1. Header, cookie, CORS, TLS and error-leak checks (L0, L1) against the mock server, with test mocks that contain each weakness and a hardened twin.
2. Runner, budget and `--dry-run`, report outputs.
3. ~~L2 resilience checks~~ Done for slow connections and connection limits (`--resilience`); the overload ramp is left.
4. AI layer wiring (`--ai`), with the offline fallback as the default path in tests.
