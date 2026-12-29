---
title: "API Surface"
aliases:
  - "/docs/design/api-surface/"
---

# API Surface Design

Detailed API surface for the scafctl REST API server. All endpoints use JSON request/response bodies and follow REST conventions.

## Base URL

```
http://localhost:8080
```

Version-prefixed endpoints use `/{apiVersion}/` (default: `/v1/`).

## Authentication

- **Method**: Entra OIDC (Azure AD) JWT Bearer tokens
- **Header**: `Authorization: Bearer <token>`
- **Public endpoints**: Health probes and metrics bypass authentication
- **Admin endpoints**: Require authentication + `admin` role claim (or localhost-only when auth is disabled)

## Response Format

### Success (single resource)

```json
{
  "fieldA": "value",
  "fieldB": 42
}
```

### Success (collection with pagination)

```json
{
  "items": [...],
  "pagination": {
    "page": 1,
    "per_page": 100,
    "total_items": 250,
    "total_pages": 3,
    "has_more": true
  }
}
```

### Error (RFC 7807 Problem Details)

```json
{
  "title": "Bad Request",
  "status": 400,
  "detail": "validation failed: name is required"
}
```

---

## Naming Conventions

| Layer | Convention | Example |
| ------- | ----------- | --------- |
| Config (YAML/JSON) | camelCase | `apiVersion`, `shutdownTimeout` |
| API response fields | snake_case | `per_page`, `total_items`, `has_more` |
| URL paths | lowercase, kebab-case for multi-word | `/v1/solutions`, `/v1/admin/reload-config` |
| Query parameters | snake_case | `per_page`, `filter` |

---

## Endpoints

### Operational (Root Router — No Auth)

| Method | Path | Description | Status Codes |
| -------- | ------ | ------------- | ------------- |
| GET | `/` | API root with HATEOAS links | 200 |
| GET | `/health` | Full health check with component status | 200 |
| GET | `/health/live` | Liveness probe | 200 |
| GET | `/health/ready` | Readiness probe | 200, 503 |
| GET | `/metrics` | Prometheus metrics | 200 |

### Solutions

| Method | Path | Description | Query Params | Status Codes |
| -------- | ------ | ------------- | ------------- | ------------- |
| POST | `/v1/solutions/run` | Run a solution (resolve + execute actions) | — | 200, 400, 422 |
| POST | `/v1/solutions/render` | Resolve inputs without executing actions | — | 200, 400, 422 |
| POST | `/v1/solutions/lint` | Lint a solution | — | 200, 400 |
| POST | `/v1/solutions/inspect` | Inspect solution structure | — | 200, 400 |
| POST | `/v1/solutions/test` | Validate solution against provider registry | — | 200, 400 |
| POST | `/v1/solutions/dryrun` | Dry-run a solution (what-if analysis) | — | 200, 400, 422 |

### Providers

| Method | Path | Description | Query Params | Status Codes |
| -------- | ------ | ------------- | ------------- | ------------- |
| GET | `/v1/providers` | List providers | `page`, `per_page`, `filter` | 200, 400 |
| GET | `/v1/providers/{name}` | Get provider details | — | 200, 404 |
| GET | `/v1/providers/{name}/schema` | Get provider schema | — | 200, 404 |

### Eval

| Method | Path | Description | Status Codes |
| -------- | ------ | ------------- | ------------- |
| POST | `/v1/eval/cel` | Evaluate CEL expression | 200, 400 |
| POST | `/v1/eval/template` | Evaluate Go template | 200, 400 |

### Catalogs

| Method | Path | Description | Query Params | Status Codes |
| -------- | ------ | ------------- | ------------- | ------------- |
| GET | `/v1/catalogs` | List catalogs | `page`, `per_page`, `filter` | 200, 400 |
| GET | `/v1/catalogs/{name}` | Get catalog details | — | 200, 404 |
| GET | `/v1/catalogs/{name}/solutions` | List catalog solutions | `page`, `per_page` | 200, 404 |
| POST | `/v1/catalogs/sync` | Sync catalogs (planned) | — | 200, 400 |

### Schemas

| Method | Path | Description | Query Params | Status Codes |
| -------- | ------ | ------------- | ------------- | ------------- |
| GET | `/v1/schemas` | List schemas | `page`, `per_page` | 200 |
| GET | `/v1/schemas/{name}` | Get schema | — | 200, 404 |
| POST | `/v1/schemas/validate` | Validate against schema | — | 200, 400, 422 |

### Config

| Method | Path | Description | Status Codes |
| -------- | ------ | ------------- | ------------- |
| GET | `/v1/config` | Get current config | 200 |
| GET | `/v1/settings` | Get runtime settings | 200 |

### Snapshots

| Method | Path | Description | Query Params | Status Codes |
| -------- | ------ | ------------- | ------------- | ------------- |
| GET | `/v1/snapshots` | List snapshots (planned) | `page`, `per_page` | 200 |
| GET | `/v1/snapshots/{id}` | Get snapshot details (planned) | — | 200, 404 |

### Explain & Diff

| Method | Path | Description | Status Codes |
| -------- | ------ | ------------- | ------------- |
| POST | `/v1/explain` | Explain a solution | 200, 400 |
| POST | `/v1/diff` | Diff solutions | 200, 400 |

### Admin

| Method | Path | Description | Authorization | Status Codes |
| -------- | ------ | ------------- | -------------- | ------------- |
| GET | `/v1/admin/info` | Server info | admin role / localhost | 200, 403 |
| POST | `/v1/admin/reload-config` | Hot-reload config (planned) | admin role / localhost | 200, 403 |
| POST | `/v1/admin/clear-cache` | Clear caches (planned) | admin role / localhost | 200, 403 |

### Documentation (Auto-Generated by Huma)

| Method | Path | Description | Status Codes |
| -------- | ------ | ------------- | ------------- |
| GET | `/v1/docs` | Interactive API documentation | 200 |
| GET | `/v1/openapi.json` | OpenAPI specification (JSON) | 200 |

---

## Common Query Parameters

| Parameter | Type | Description | Default | Constraints |
| ----------- | ------ | ------------- | --------- | ------------- |
| `page` | int | Page number (1-indexed) | 1 | 1–10000 |
| `per_page` | int | Items per page | 100 | 1–1000 |
| `filter` | string | CEL filter expression | — | max 2000 chars |

## Global Status Codes

These status codes can be returned by any endpoint, in addition to endpoint-specific codes:

| Code | Condition |
| ------ | ----------- |
| 401 Unauthorized | Missing or invalid auth token (when auth is enabled) |
| 403 Forbidden | Insufficient role (admin endpoints), or non-loopback with auth disabled |
| 405 Method Not Allowed | HTTP method not supported for this resource |
| 413 Request Entity Too Large | Request body exceeds `maxRequestSize` (default 10 MB) |
| 429 Too Many Requests | Rate limit exceeded (includes `Retry-After` header) |
| 503 Service Unavailable | Server is shutting down (readiness probe only) |

---

## Middleware Stack

The API uses a two-layer middleware architecture. Health probes and metrics bypass the API middleware entirely.

### Global Middleware (All Routes)

| Order | Middleware | Purpose |
| ------- | ----------- | --------- |
| 1 | Panic Recovery | Catches panics, logs stack trace, returns 500 |
| 2 | Request ID | Assigns a request ID (client `X-Request-Id` or generated), logged as `requestID` |
| 3 | Flight ID | Correlation ID spanning the full request lifecycle |
| 4 | Tracing | OpenTelemetry root span per request (when `tracing.enabled`; versioned paths only) |
| 5 | Strip Slashes | Normalizes trailing slashes in URLs |
| 6 | Request Logging | Structured log of method, path, status, duration, `requestID`, and `traceID` (when traced) |
| 7 | Token Passthrough | Forwards allow-listed caller tokens to providers (when configured) |

Tracing sits ahead of every other middleware it covers, so its span records
the full request -- including host-allowlist, auth, and rate-limit
rejections -- and request/audit logs carry the matching `traceID`. Spans are
named `{method} {route}` (for example `POST /v1/solutions/run`) once chi has
matched a route; requests that never match a route keep the method-only name.

### API Middleware (Business Endpoints)

| Order | Middleware | Purpose |
| ------- | ----------- | --------- |
| 0 | Host Allowlist | Rejects unexpected `Host` headers (DNS-rebinding protection); no-op when `allowedHosts` is empty |
| 1 | CORS | Cross-Origin Resource Sharing (configurable) |
| 2 | Timeout | Request timeout enforcement |
| 3 | Throttle | Max concurrent in-flight requests |
| 4 | Authentication | Entra OIDC JWT validation |
| 4b | Admin Authorization | `/v1/admin/*` only: requires the `admin` role, or a loopback peer when auth is disabled |
| 5 | Rate Limiting | Per-IP sliding window limiter |
| 6 | Max Body Size | Request body size validation |
| 7 | Compression | gzip response compression |
| 8 | Security Headers | CSP, X-Frame-Options, HSTS, etc. |
| 9 | Metrics | OpenTelemetry metrics collection |
| 10 | Audit Logging | Structured audit logs with field redaction, `requestID`, and `traceID` (when traced) |

---

## Rate Limiting

When rate limiting is enabled, every API response includes standard rate limit headers:

| Header | Description |
| -------- | ------------- |
| `X-RateLimit-Limit` | Maximum requests allowed in the window |
| `X-RateLimit-Remaining` | Requests remaining in the current window |
| `X-RateLimit-Reset` | Unix timestamp when the rate limit window resets |
| `Retry-After` | Duration until retry is allowed (only on 429 responses) |

---

## Security

### Security Headers

All API responses include the following security headers:

| Header | Value |
| -------- | ------- |
| `X-Content-Type-Options` | `nosniff` |
| `X-Frame-Options` | `DENY` |
| `Content-Security-Policy` | `default-src 'none'` |
| `X-XSS-Protection` | `0` |
| `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `Permissions-Policy` | `camera=(), microphone=(), geolocation=()` |
| `Strict-Transport-Security` | `max-age=63072000; includeSubDomains; preload` (TLS only) |

### TLS Support

The server supports TLS with configurable certificate and key paths. When TLS is enabled, HSTS headers are automatically added to all responses.

### CEL Filter Sandboxing

User-supplied filter expressions are evaluated with:

- **Cost limit**: 10,000 (lower than CLI default of 1,000,000)
- **Read-only**: No I/O, no mutations, no filesystem access
- **Max length**: 2,000 characters

### Audit Log Redaction

Request bodies in audit logs have sensitive fields redacted:

- Fields matching `password`, `secret`, `token`, `key`, `credential`, `authorization` → `[REDACTED]`

### Admin Authorization

| Auth State | Admin Access |
| ----------- | ------------- |
| Entra OIDC enabled | Requires `admin` role in JWT claims |
| Auth disabled | Localhost-only (non-loopback -> 403) |

The loopback check reads only the peer address (`RemoteAddr`). Proxy headers
(`X-Forwarded-For`, `Forwarded`, `X-Real-IP`) are never trusted to *grant*
access -- a remote caller cannot claim to be localhost by setting them.

**Reverse-proxy caveat:** when the server is fronted by a proxy on the same
host, every forwarded request arrives with `RemoteAddr = 127.0.0.1`, which would
otherwise satisfy the loopback check for internet callers. To close that, a
loopback request carrying any proxy-hop header is **denied** rather than
allowed, since those headers prove a hop occurred. Operators fronting the server
with a proxy should additionally block `/v1/admin/` at the proxy and enable
authentication.

---

## Server Configuration

The API server is configured via the `apiServer` section in the scafctl config file:

| Field | Type | Default | Description |
| ------- | ------ | --------- | ------------- |
| `host` | string | `127.0.0.1` | Bind address. Binding a non-loopback address with auth disabled logs a startup warning. |
| `port` | int | `8080` | Listen port |
| `apiVersion` | string | `v1` | URL path version prefix |
| `requestTimeout` | string | `60s` | Per-request timeout (also used for `ReadTimeout`/`WriteTimeout`) |
| `idleTimeout` | string | `60s` | Keep-alive idle connection timeout. When unset, Go falls back to `ReadTimeout`, so the default matches `requestTimeout` rather than extending it. |
| `maxHeaderBytes` | int | `1048576` | Max size of request headers in bytes. Capped at 4 MB; a larger value is **rejected at startup** by config validation. |
| `shutdownTimeout` | string | `30s` | Graceful shutdown window |
| `maxConcurrent` | int | `1000` | Max concurrent in-flight requests |
| `maxRequestSize` | int64 | `10485760` | Max request body size (bytes) |
| `allowedHosts` | []string | -- | Permitted `Host` header values (DNS-rebinding protection). **Empty means every Host is accepted.** Supports `*.example.com` wildcards (subdomains at any depth, but **not** the bare apex -- list it separately). A bare `*` is the explicit accept-everything opt-out; a non-empty list whose entries are *all* blank or malformed is **rejected at startup** rather than silently disabling the check. Capped at 50 entries, enforced at startup. Applies to `/v1/*` only; `/health` and `/metrics` are exempt so k8s probes keep working. |
| `compression.level` | int | `6` | Gzip compression level |
| `cors.enabled` | bool | `false` | Enable CORS |
| `cors.allowedOrigins` | []string | — | Allowed origins |
| `cors.allowedMethods` | []string | — | Allowed HTTP methods |
| `cors.allowedHeaders` | []string | — | Allowed headers |
| `cors.maxAge` | int | — | Preflight cache duration (seconds) |
| `tls.enabled` | bool | `false` | Enable TLS |
| `tls.cert` | string | — | Path to TLS certificate |
| `tls.key` | string | — | Path to TLS private key |
| `auth.azureOIDC.enabled` | bool | `false` | Enable Entra OIDC auth |
| `auth.azureOIDC.tenantId` | string | — | Azure AD tenant ID |
| `auth.azureOIDC.clientId` | string | — | Azure AD client ID |
| `rateLimit.global.maxRequests` | int | `100` | Max requests per window. Applied by default -- unset does not mean disabled, and `0` denies every request, so running unlimited means setting a very high value |
| `rateLimit.global.window` | string | `1m` | Rate limit window duration |
| `rateLimit.global.trustProxy` | bool | `false` | Key the limiter on `X-Forwarded-For`/`X-Real-IP` instead of `RemoteAddr`. Only enable behind a proxy that sanitizes those headers, or clients can spoof their IP to bypass the limit |
| `audit.enabled` | bool | `false` | Enable audit logging |
| `tracing.enabled` | bool | `false` | Enable OpenTelemetry tracing |
| `plugins.allowExternal` | bool | `false` | Allow loading external plugins declared in `bundle.plugins` |
| `plugins.allowedPlugins` | []string | -- | Catalog-qualified plugin allowlist (`catalog/plugin` or `catalog/*`); capped at 200 entries |
| `plugins.deniedPlugins` | []string | `["exec"]` | Plugin denylist (`plugin`, `catalog/plugin`, or `catalog/*`); set `[]` to clear default; capped at 200 entries |
| `plugins.allowedCatalogs` | []string | -- | Permitted catalog names for plugin fetches; capped at 50 entries |
| `sandbox.allowedEnvPrefixes` | []string | `[]` | Environment variable name prefixes readable via `env` provider in API mode (empty = deny all; capped at 100 entries) |
| `sandbox.allowedUpstreamHosts` | []string | `[]` | Outbound upstream host or `scheme://host` allowlist for `http` and `parameter` `fetch` in API mode (capped at 200 entries) |

### Where these bounds are enforced

The `maximum` / `maxItems` struct tags on `APIServerConfig` describe the bounds
to schema consumers, but the config loader does not apply struct tags. The
values above are therefore checked by `APIServerConfig.Validate`, which runs on
every path that can start a server:

- `config.Manager.Load` -- the file/env/flag configuration path used by
  `scafctl serve`.
- `api.NewServer` -- the embedder path. `NewServer(WithServerConfig(cfg))`
  accepts a hand-built config that never went through the loader, so it
  validates before constructing anything and returns an error on a violation.
- `api.SetupMiddleware` -- exported separately, takes its own
  `*config.APIServerConfig`, and is the only consumer of `allowedHosts`.

Embedder note: `NewServer` and `SetupMiddleware` return an error for an
`apiServer` config that exceeds a documented bound. A limit that only the
file-loading path honours is not a limit, so this is deliberate -- but an
embedder that was previously passing an out-of-bounds value will now fail at
construction instead of silently running unbounded.
