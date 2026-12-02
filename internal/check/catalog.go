package check

// Catalog is the full list of checks. It is data on purpose: the docs table,
// the report and the tests all read this one list.
var Catalog = []Def{
	// ---- Headers (L0: one GET per page) ----
	{ID: "hdr.hsts.missing", Category: CatHeaders, Title: "No Strict-Transport-Security on an HTTPS site", Severity: Medium, Level: L0, Requests: 1,
		What: "HTTPS response without a Strict-Transport-Security header", Fix: "Send Strict-Transport-Security: max-age=31536000; includeSubDomains once every subdomain serves HTTPS.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Strict-Transport-Security", CWE: "CWE-319", Safety: "One ordinary GET."},
	{ID: "hdr.hsts.weak", Category: CatHeaders, Title: "HSTS max-age is short", Severity: Low, Level: L0, Requests: 0,
		What: "max-age below 15552000 (180 days)", Fix: "Raise max-age to at least 15552000, ideally 31536000.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Strict-Transport-Security", Safety: "Reads the response already fetched."},
	{ID: "hdr.csp.missing", Category: CatHeaders, Title: "No Content-Security-Policy", Severity: Medium, Level: L0, Requests: 0,
		What: "HTML response without a Content-Security-Policy header", Fix: "Start with default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'self' and loosen only what the page needs.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/CSP", CWE: "CWE-693", Safety: "Reads the response already fetched."},
	{ID: "hdr.csp.unsafe", Category: CatHeaders, Title: "CSP allows inline or eval scripts, or a wildcard source", Severity: Medium, Level: L0, Requests: 0,
		What: "script-src or default-src contains 'unsafe-inline', 'unsafe-eval', a bare * or http:", Fix: "Use nonces or hashes instead of 'unsafe-inline', drop 'unsafe-eval', list exact origins.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/CSP", CWE: "CWE-1021", Safety: "Reads the response already fetched."},
	{ID: "hdr.nosniff.missing", Category: CatHeaders, Title: "No X-Content-Type-Options: nosniff", Severity: Low, Level: L0, Requests: 0,
		What: "header absent or not nosniff", Fix: "Send X-Content-Type-Options: nosniff on all responses.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/X-Content-Type-Options", CWE: "CWE-430", Safety: "Reads the response already fetched."},
	{ID: "hdr.framing.missing", Category: CatHeaders, Title: "Page can be framed by any site (clickjacking)", Severity: Medium, Level: L0, Requests: 0,
		What: "neither X-Frame-Options nor CSP frame-ancestors on an HTML response", Fix: "Send Content-Security-Policy: frame-ancestors 'self' (and X-Frame-Options: SAMEORIGIN for old browsers).", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/X-Frame-Options", CWE: "CWE-1021", Safety: "Reads the response already fetched."},
	{ID: "hdr.referrer.missing", Category: CatHeaders, Title: "No Referrer-Policy", Severity: Low, Level: L0, Requests: 0,
		What: "header absent", Fix: "Send Referrer-Policy: strict-origin-when-cross-origin or stricter.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Referrer-Policy", Safety: "Reads the response already fetched."},
	{ID: "hdr.permissions.missing", Category: CatHeaders, Title: "No Permissions-Policy", Severity: Info, Level: L0, Requests: 0,
		What: "header absent", Fix: "Send a Permissions-Policy that turns off camera, microphone and geolocation unless the site uses them.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Permissions-Policy", Safety: "Reads the response already fetched."},
	{ID: "hdr.banner.version", Category: CatHeaders, Title: "Server or framework version disclosed", Severity: Low, Level: L0, Requests: 0,
		What: "Server, X-Powered-By, X-AspNet-Version or similar carries a product with a version number", Fix: "Remove the version (server_tokens off; ServerTokens Prod; remove X-Powered-By).", Ref: "https://owasp.org/www-project-secure-headers/", CWE: "CWE-200", Safety: "Reads the response already fetched."},
	{ID: "hdr.cache.sensitive", Category: CatHeaders, Title: "Sensitive page may be cached", Severity: Low, Level: L0, Requests: 0, NeedsInput: "paths that need login (Inputs.Paths)",
		What: "a page that sets a session cookie or is listed as sensitive lacks Cache-Control: no-store", Fix: "Send Cache-Control: no-store on authenticated and personal pages.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Cache-Control", CWE: "CWE-524", Safety: "Reads the response already fetched."},

	// ---- Cookies (L0) ----
	{ID: "cookie.secure.missing", Category: CatCookies, Title: "Cookie without Secure on an HTTPS site", Severity: Medium, Level: L0, Requests: 0,
		What: "Set-Cookie lacks the Secure attribute", Fix: "Add Secure so the cookie never travels over plain HTTP.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#restrict_access_to_cookies", CWE: "CWE-614", Safety: "Reads the response already fetched."},
	{ID: "cookie.httponly.missing", Category: CatCookies, Title: "Session cookie readable by scripts", Severity: Medium, Level: L0, Requests: 0,
		What: "cookie that looks like a session (name contains sess, sid, auth, token, jwt) lacks HttpOnly", Fix: "Add HttpOnly to session and auth cookies.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#restrict_access_to_cookies", CWE: "CWE-1004", Safety: "Reads the response already fetched."},
	{ID: "cookie.samesite.missing", Category: CatCookies, Title: "Cookie without SameSite", Severity: Low, Level: L0, Requests: 0,
		What: "Set-Cookie has no SameSite, or SameSite=None without Secure", Fix: "Set SameSite=Lax (or Strict). Use None only with Secure and a real cross-site need.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers/Set-Cookie#samesitesamesite-value", CWE: "CWE-1275", Safety: "Reads the response already fetched."},
	{ID: "cookie.prefix.unused", Category: CatCookies, Title: "Session cookie does not use the __Host- prefix", Severity: Info, Level: L0, Requests: 0,
		What: "session cookie name lacks __Host- or __Secure-", Fix: "Name session cookies __Host-<name> with Secure, Path=/ and no Domain.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#cookie_prefixes", Safety: "Reads the response already fetched."},
	{ID: "cookie.domain.broad", Category: CatCookies, Title: "Cookie scoped to the whole parent domain", Severity: Low, Level: L0, Requests: 0,
		What: "Domain attribute set, so sibling subdomains receive the cookie", Fix: "Drop the Domain attribute so the cookie stays on the exact host.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/Cookies#define_where_cookies_are_sent", CWE: "CWE-565", Safety: "Reads the response already fetched."},

	// ---- TLS (L0: handshakes only, no HTTP request) ----
	{ID: "tls.version.legacy", Category: CatTLS, Title: "TLS 1.0 or 1.1 accepted", Severity: High, Level: L0, Requests: 2,
		What: "a handshake with maximum version TLS 1.1 succeeds", Fix: "Allow TLS 1.2 and 1.3 only.", Ref: "https://datatracker.ietf.org/doc/html/rfc8996", CWE: "CWE-326", Safety: "Two TLS handshakes, no application data."},
	{ID: "tls.version.no13", Category: CatTLS, Title: "TLS 1.3 not offered", Severity: Low, Level: L0, Requests: 1,
		What: "a handshake restricted to TLS 1.3 fails", Fix: "Enable TLS 1.3.", Ref: "https://datatracker.ietf.org/doc/html/rfc8446", Safety: "One TLS handshake."},
	{ID: "tls.cipher.weak", Category: CatTLS, Title: "Weak cipher suite accepted (TLS 1.2)", Severity: Medium, Level: L0, Requests: 4,
		What: "a handshake offering only CBC, 3DES or RSA-key-exchange suites from Go's tls.InsecureCipherSuites list succeeds", Fix: "Prefer ECDHE with AES-GCM or ChaCha20-Poly1305; remove CBC, 3DES and static RSA key exchange.", Ref: "https://ssl-config.mozilla.org/", CWE: "CWE-327", Safety: "A few TLS handshakes. Limit: Go cannot offer SSLv3 or RC4, so those are not tested and the report says so."},
	{ID: "tls.cert.expiry", Category: CatTLS, Title: "Certificate expired or expiring soon", Severity: High, Level: L0, Requests: 1,
		What: "leaf certificate not valid now (High) or expires within 30 days (Medium)", Fix: "Renew the certificate and automate renewal (ACME).", Ref: "https://letsencrypt.org/docs/", CWE: "CWE-298", Safety: "One TLS handshake."},
	{ID: "tls.cert.untrusted", Category: CatTLS, Title: "Certificate chain or hostname not valid", Severity: High, Level: L0, Requests: 1,
		What: "verification against the system roots fails: self-signed, missing intermediate or name mismatch", Fix: "Serve the full chain and a certificate that lists the host name.", Ref: "https://developer.mozilla.org/en-US/docs/Web/Security/Transport_Layer_Security", CWE: "CWE-295", Safety: "One TLS handshake. Skipped for local mock targets that use a test certificate (reported as info)."},
	{ID: "tls.cert.weakkey", Category: CatTLS, Title: "Weak certificate key or signature", Severity: Medium, Level: L0, Requests: 0,
		What: "RSA key under 2048 bits, or a SHA-1 or MD5 signature", Fix: "Use RSA 2048+ or ECDSA P-256 with a SHA-256 signature.", Ref: "https://ssl-config.mozilla.org/", CWE: "CWE-326", Safety: "Reads the certificate already received."},
	{ID: "tls.redirect.http", Category: CatTLS, Title: "Plain HTTP does not redirect to HTTPS", Severity: Medium, Level: L1, Requests: 1,
		What: "GET on port 80 of the same host returns content instead of a redirect to https", Fix: "Redirect all HTTP to HTTPS with 301 or 308.", Ref: "https://developer.mozilla.org/en-US/docs/Web/Security/Transport_Layer_Security", CWE: "CWE-319", Safety: "One GET to the owned host; the redirect is not followed."},
	{ID: "tls.alpn.noh2", Category: CatTLS, Title: "HTTP/2 not offered", Severity: Info, Level: L0, Requests: 1,
		What: "ALPN negotiation does not return h2", Fix: "Enable HTTP/2 on the TLS listener.", Ref: "https://datatracker.ietf.org/doc/html/rfc9113", Safety: "One TLS handshake."},

	// ---- CORS (L1: a fixed set of Origin variants) ----
	{ID: "cors.reflect.credentials", Category: CatCORS, Title: "Any Origin reflected together with credentials", Severity: High, Level: L1, Requests: 3,
		What: "Origin: https://classload-check.invalid is echoed in Access-Control-Allow-Origin with Access-Control-Allow-Credentials: true", Fix: "Allow only an explicit list of origins; never reflect the request Origin with credentials.", Ref: "https://portswigger.net/web-security/cors", CWE: "CWE-942", Safety: "Plain requests carrying a made-up .invalid Origin. No third-party host is contacted."},
	{ID: "cors.wildcard.credentials", Category: CatCORS, Title: "Wildcard origin on an endpoint that sets cookies", Severity: Medium, Level: L1, Requests: 1,
		What: "Access-Control-Allow-Origin: * on a response that also sets a cookie or needs Authorization", Fix: "Use an explicit origin list for authenticated endpoints.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS", CWE: "CWE-942", Safety: "Reads one response."},
	{ID: "cors.null.origin", Category: CatCORS, Title: "Origin: null accepted", Severity: Medium, Level: L1, Requests: 1,
		What: "Access-Control-Allow-Origin: null returned for Origin: null", Fix: "Never allow the null origin.", Ref: "https://portswigger.net/web-security/cors", CWE: "CWE-942", Safety: "One request with Origin: null."},
	{ID: "cors.origin.match.loose", Category: CatCORS, Title: "Origin check matches by prefix or suffix", Severity: Medium, Level: L1, Requests: 2,
		What: "https://<target-host>.classload-check.invalid and https://x<target-host> are accepted", Fix: "Compare the full origin against an exact allowlist.", Ref: "https://portswigger.net/web-security/cors", CWE: "CWE-346", Safety: "Two requests with made-up .invalid origins."},
	{ID: "cors.preflight.open", Category: CatCORS, Title: "Preflight allows every method and header", Severity: Low, Level: L1, Requests: 1,
		What: "OPTIONS preflight returns Access-Control-Allow-Methods or -Headers as * or lists DELETE/PUT for an origin that should not have them", Fix: "List only the methods and headers the front end needs.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS", Safety: "One OPTIONS request."},
	{ID: "cors.vary.missing", Category: CatCORS, Title: "Dynamic CORS answer without Vary: Origin", Severity: Low, Level: L1, Requests: 0,
		What: "Access-Control-Allow-Origin differs by request Origin but Vary lacks Origin, so a cache can serve the wrong answer", Fix: "Add Vary: Origin.", Ref: "https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS#origin", Safety: "Uses responses already fetched."},

	// ---- Error leakage and exposure (L1: bounded, fixed lists) ----
	{ID: "err.stacktrace", Category: CatErrors, Title: "Error response shows a stack trace or file path", Severity: Medium, Level: L1, Requests: 3,
		What: "a 404 path, an unsupported method and (if configured) a malformed JSON body return text matching trace, panic, 'at <file>:<line>', a drive path or a framework debug page", Fix: "Turn debug mode off in production and return a generic error body; log details server side.", Ref: "https://owasp.org/www-community/Improper_Error_Handling", CWE: "CWE-209", Safety: "Three ordinary error-provoking requests, no payloads that attack anything."},
	{ID: "err.sql.text", Category: CatErrors, Title: "Error response shows database error text", Severity: Medium, Level: L1, Requests: 0,
		What: "error bodies already fetched contain a database engine name with error words (e.g. 'SQLSTATE', 'ORA-', 'syntax error at or near')", Fix: "Catch database errors and return a generic message.", Ref: "https://owasp.org/www-community/Improper_Error_Handling", CWE: "CWE-209", Safety: "Reads bodies already fetched; sends no SQL."},
	{ID: "exp.files.well-known", Category: CatExposure, Title: "Sensitive file or admin path reachable", Severity: High, Level: L1, Requests: 20,
		What: "GET on a fixed list of 20 paths (/.git/HEAD, /.env, /.DS_Store, /server-status, /actuator/env, /debug/pprof/, /phpinfo.php, /backup.zip, /config.json and similar) returns 200 with matching content", Fix: "Block the path at the web server, remove the file from the web root, and rotate any secret that was exposed.", Ref: "https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/", CWE: "CWE-538", Safety: "A fixed list, not a wordlist; GET only; at most 4 KiB read; the evidence is redacted and secrets in it are masked before the report."},
	{ID: "exp.dirlist", Category: CatExposure, Title: "Directory listing enabled", Severity: Medium, Level: L0, Requests: 0,
		What: "a response body looks like an auto-index ('Index of /')", Fix: "Disable autoindex.", Ref: "https://cwe.mitre.org/data/definitions/548.html", CWE: "CWE-548", Safety: "Reads bodies already fetched."},
	{ID: "exp.trace.enabled", Category: CatExposure, Title: "TRACE method enabled", Severity: Low, Level: L1, Requests: 1,
		What: "a TRACE request returns 200 and echoes the request", Fix: "Disable TRACE (TraceEnable off; limit_except).", Ref: "https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/06-Test_HTTP_Methods", CWE: "CWE-16", Safety: "One TRACE request, which only echoes."},
	{ID: "exp.methods.options", Category: CatExposure, Title: "OPTIONS advertises risky methods", Severity: Info, Level: L1, Requests: 1,
		What: "Allow header lists PUT, DELETE or PATCH on a page that should be read-only", Fix: "Restrict methods per route. Classload never sends PUT or DELETE.", Ref: "https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/02-Configuration_and_Deployment_Management_Testing/06-Test_HTTP_Methods", Safety: "One OPTIONS request."},

	// ---- Redirects (L1, only on endpoints the user names) ----
	{ID: "hdr.ratelimit.missing", Category: CatHeaders, Title: "No rate-limit headers on any response", Severity: Info, Level: L0, Requests: 0,
		What: "reads the responses already fetched: none carries RateLimit, X-RateLimit-* or Retry-After, so throttling is not advertised", Fix: "Send RateLimit-Limit/RateLimit-Remaining (draft RFC) or X-RateLimit-* headers, and 429 with Retry-After when limiting.", Ref: "https://datatracker.ietf.org/doc/draft-ietf-httpapi-ratelimit-headers/", CWE: "CWE-770", Safety: "Passive: no extra requests."},
	{ID: "exp.robots.sanity", Category: CatExposure, Title: "robots.txt problems: dead sitemaps or sensitive paths disclosed", Severity: Low, Level: L0, Requests: 4,
		What: "GET /robots.txt; follows up to 3 same-host Sitemap references and checks they answer 200 with XML, and flags Disallow entries that name sensitive-looking paths (/admin, /backup, /internal)", Fix: "Keep sitemap URLs in robots.txt working. Never rely on Disallow to hide anything: remove sensitive paths from robots.txt and protect them with authentication.", Ref: "https://developers.google.com/search/docs/crawling-indexing/robots/robots_txt", CWE: "CWE-200", Safety: "At most 4 GETs, only to the pinned host."},
	{ID: "redir.open", Category: CatRedirect, Title: "Open redirect", Severity: Medium, Level: L1, Requests: 6, NeedsInput: "redirect endpoints (Inputs.RedirectURLs) and parameter name",
		What: "setting the redirect parameter to https://classload-check.invalid, //classload-check.invalid or /\\classload-check.invalid makes Location point there", Fix: "Allow only relative paths or an exact allowlist of destinations.", Ref: "https://cheatsheetseries.owasp.org/cheatsheets/Unvalidated_Redirects_and_Forwards_Cheat_Sheet.html", CWE: "CWE-601", Safety: "The client does not follow redirects and the target is a reserved .invalid name, so no third party is contacted."},

	// ---- Auth abuse (L1, owned test account only) ----
	{ID: "auth.ratelimit.none", Category: CatAuth, Title: "No rate limiting observed", Severity: Medium, Level: L1, Requests: 30, NeedsInput: "an endpoint (Inputs.APIPath)",
		What: "30 requests in a short burst to one endpoint all succeed with no 429, no Retry-After and no X-RateLimit headers", Fix: "Add per-client and per-endpoint rate limits that return 429 with Retry-After.", Ref: "https://owasp.org/www-project-web-security-testing-guide/latest/4-Web_Application_Security_Testing/10-Business_Logic_Testing/", CWE: "CWE-770", Safety: "30 sequential requests, far below every default cap."},
	{ID: "auth.lockout.none", Category: CatAuth, Title: "No lockout or throttling after repeated failed logins", Severity: Medium, Level: L1, Requests: 12, NeedsInput: "login URL, form and a test account the owner created for this",
		What: "12 wrong-password attempts for the named test user (one fixed wrong string, never a list) are all answered the same way, with no delay, lock, captcha challenge or 429", Fix: "Throttle or lock after about 5 failures per account and per source, with exponential delay.", Ref: "https://wstg.owasp.org/latest/08-Authentication/03-Testing_for_Weak_Lock_Out_Mechanism", CWE: "CWE-307", Safety: "Runs only with an explicit test user; 12 attempts; never uses a password list or other accounts; never runs on a non-local target unless the user typed the account."},
	{ID: "auth.enum.response", Category: CatAuth, Title: "Login answers differ for known and unknown users", Severity: Low, Level: L1, Requests: 4, NeedsInput: "login URL, test user",
		What: "a wrong password for the test user and a wrong password for a made-up user give different status, body or timing (over 2 samples each)", Fix: "Return the same message and similar timing for both cases.", Ref: "https://wstg.owasp.org/latest/04-Authentication_Testing/03-Testing_for_Account_Enumeration_and_Guessable_User_Account", CWE: "CWE-204", Safety: "Four login attempts with a made-up user name."},

	// ---- Resilience (L2: needs --resilience and a second confirmation) ----
	{ID: "res.slowheaders", Category: CatResilience, Title: "Server keeps half-sent requests open (slowloris style)", Severity: Medium, Level: L2, Requests: 30,
		What: "30 connections send request headers a byte every 2 seconds. Pass: the server closes them (408, 400 or reset) within its header timeout, and a normal probe keeps answering inside 2x its baseline latency.", Fix: "Set read-header and idle timeouts (nginx client_header_timeout, Go ReadHeaderTimeout, Apache mod_reqtimeout) and a per-IP connection limit.", Ref: "https://owasp.org/www-community/attacks/Slowloris", CWE: "CWE-400", Safety: "At most 30 connections (hard cap 200), 20 s hold, one source, counted against safety MaxVUs, and the run stops when the probe latency passes 10x baseline."},
	{ID: "res.slowbody", Category: CatResilience, Title: "Server keeps slow request bodies open", Severity: Medium, Level: L2, Requests: 30, NeedsInput: "an endpoint (Inputs.APIPath)",
		What: "30 POSTs to a named endpoint announce a body and send it at 1 byte per 2 seconds. Pass: the server times out the body read.", Fix: "Set body read timeouts and size limits (client_body_timeout, ReadTimeout, mod_reqtimeout).", Ref: "https://owasp.org/www-community/attacks/Slow_Read", CWE: "CWE-400", Safety: "Same caps as res.slowheaders; the body is a fixed harmless string."},
	{ID: "res.headerlimit", Category: CatResilience, Title: "Oversized request headers not rejected cleanly", Severity: Low, Level: L1, Requests: 4,
		What: "headers of 8 KiB, 16 KiB, 64 KiB and 100 headers are answered with 431 or 400. A 5xx, a hang or a reset is reported.", Fix: "Set explicit header size limits (large_client_header_buffers, MaxHeaderBytes) that return 431.", Ref: "https://datatracker.ietf.org/doc/html/rfc6585#section-5", CWE: "CWE-400", Safety: "Four requests, at most 64 KiB each."},
	{ID: "res.bodylimit", Category: CatResilience, Title: "Request body size limit missing", Severity: Low, Level: L1, Requests: 3, NeedsInput: "a POST endpoint (Inputs.APIPath)",
		What: "bodies of 256 KiB, 2 MiB and 8 MiB to the named endpoint. Pass: 413 or 400 for the 8 MiB body, not 2xx, a 5xx or a hang.", Fix: "Set a maximum body size (client_max_body_size, MaxBytesReader).", Ref: "https://datatracker.ietf.org/doc/html/rfc9110#name-413-content-too-large", CWE: "CWE-770", Safety: "Three requests, 10 MiB in total, counted against the run byte budget (default 16 MiB) before they are sent."},
	{ID: "res.overload.degrade", Category: CatResilience, Title: "Overload degrades badly", Severity: Medium, Level: L2, Requests: 0, NeedsInput: "an endpoint (Inputs.APIPath)",
		What: "a ramp up to ResilienceConfig.OverloadMaxRPS. Pass: the target answers excess load with fast 429/503 (rejections under 100 ms at p95), not timeouts or resets, 5xx bodies leak nothing, and p95 recovers to 1.5x baseline within RecoveryWindow after the ramp stops.", Fix: "Add load shedding or a bounded queue, return 503 with Retry-After, and set upstream timeouts.", Ref: "https://sre.google/sre-book/handling-overload/", CWE: "CWE-400", Safety: "Uses the engine under safety caps (default peak 200 req/s, never above MaxRPS), stops at 30% errors with a clear message."},
	{ID: "res.connlimit", Category: CatResilience, Title: "No limit on connections from one client", Severity: Info, Level: L2, Requests: 100,
		What: "opens up to 100 idle keep-alive connections from one source and checks if the server refuses or reaps them", Fix: "Cap connections per IP and set keep-alive and idle timeouts.", Ref: "https://nginx.org/en/docs/http/ngx_http_limit_conn_module.html", CWE: "CWE-770", Safety: "100 idle connections, 15 s, counted against MaxVUs."},
}

// ByID returns a catalog entry.
func ByID(id string) (Def, bool) {
	for _, d := range Catalog {
		if d.ID == id {
			return d, true
		}
	}
	return Def{}, false
}

// Excluded lists, in words, what the check module will never do. The docs and
// the CLI help print this list, and the safety critic tests against it.
var Excluded = []string{
	"No injection payloads (SQL, NoSQL, command, template, XSS, XXE, path traversal strings).",
	"No password, username or path wordlists. The only credentials are one named test account the owner provides.",
	"No attempts to bypass authentication, authorisation or rate limits (no header spoofing such as X-Forwarded-For).",
	"No exploitation, shell, file write, data extraction or proof-of-concept payloads. Findings are evidence of a weakness, not a break-in.",
	"No DELETE, PUT or PATCH requests. POST only to the endpoint the owner names, with a harmless fixed body.",
	"No requests to any host other than the checked target, its allowlisted hosts and the reserved .invalid names used as inert redirect and CORS probes. Redirects are not followed to unlisted hosts.",
	"No port scanning, no subdomain discovery, no scanning of other IPs.",
	"No traffic beyond the budget and the safety caps. Resilience checks need --resilience and a second typed confirmation.",
	"Never duoforge.online or any host on the safety blocklist.",
	"No required LLM, no paid API, no telemetry: every check is deterministic. The optional AI layer (docs/check.md section 8) never contacts the target and never executes anything.",
}
