# go-notifier

[![CI](https://github.com/webstudiobond/go-notifier/actions/workflows/ci.yml/badge.svg)](https://github.com/webstudiobond/go-notifier/actions/workflows/ci.yml)
[![GitHub last commit](https://img.shields.io/github/last-commit/webstudiobond/go-notifier)](https://github.com/webstudiobond/go-notifier/commits/main)
[![GitHub issues](https://img.shields.io/github/issues/webstudiobond/go-notifier)](https://github.com/webstudiobond/go-notifier/issues)
[![GitHub repo size](https://img.shields.io/github/repo-size/webstudiobond/go-notifier)](https://github.com/webstudiobond/go-notifier)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

Out-of-process SMTP relay and messenger dispatcher for [wordpress-docker](https://github.com/webstudiobond/wordpress-docker). The wp-notify.php mu-plugin intercepts WordPress mail calls and sends JSON payloads over a local Unix domain socket.

The service runs as a static, non-root scratch container with no shell, no local MTA, and no exposed TCP ports. SMTP credentials, messenger credentials, and routed email addresses live in a single secret JSON file mounted read-only at runtime.

---

## Why it exists

Running WordPress without a local MTA avoids setuid mail binaries inside the PHP container and keeps outbound SMTP credentials out of PHP worker memory and environment variables. Outbound TLS connections and retries happen in this separate process, keeping application workers decoupled from slow or failing relays.

---

## Request flow

```text
wp-notify.php
    |
    | HTTP POST /notify over /var/run/sockets/notify/notify.sock (mode 0600)
    v
go-notifier
    |-- Token-bucket rate limiter
    |-- Body size cap (16 MiB default, scaled up to 64 MiB)
    |-- Validation (non-empty message, at least one recipient across to/cc/bcc)
    |
    +-- Synchronous SMTP (primary, optional backup failover, 12s deadline)
    |       Determines HTTP response: 200 OK or 502 Bad Gateway
    |
    +-- Asynchronous messengers (started alongside SMTP, independent of outcome)
            Max 8 concurrent deliveries, detached 30s timeout per send
            Matches normalized emails in to/cc/bcc against routing groups
            First-match regex per group, optional default target
            Deduplicates channels; merges attachment flags with logical OR
            Telegram / Matrix / ntfy (failures are logged and never fail wp_mail)
```

Runtime containment properties:

- Static Go binary on a scratch image containing only CA certificates.
- Read-only root filesystem, all Linux capabilities dropped, and privilege escalation disabled.
- Default Compose resource limits of 64 MB memory, 0.5 CPU, and 30 PIDs.
- Fixed config and socket paths compiled into the binary with no environment overrides.
- Non-debug logs omit credentials, URLs, room and chat IDs, topics, recipient addresses, and raw upstream error bodies. Full error details are emitted only at debug level.
- On termination signals, the HTTP server shuts down within 5 seconds, then in-flight messenger deliveries drain within 3 seconds, staying under Docker's 10-second default grace period.

---

## Channels

| Channel | Protocol | Transport | Payload handling |
| :--- | :--- | :--- | :--- |
| SMTP | SMTP / ESMTP | Implicit TLS (465), STARTTLS (587), or 25 | Plain text, HTML, MIME attachments, optional failover |
| Telegram | Bot API | HTTPS (api.telegram.org, TLS 1.2+) | HTML-escaped text, UTF-16 truncation at 4000 units, documents |
| Matrix | Client-Server API v3 | HTTPS by default (plain HTTP opt-in) | Plain or HTML text, file events |
| ntfy | HTTP POST | HTTPS by default (plain HTTP opt-in) | Plain text, RFC 2047 headers, binary attachments |

Outbound HTTP clients disable redirects, set explicit dial, TLS, and header timeouts, and bound response reads to 4 KiB on error responses and 64 KiB on success responses.

---

## CLI

The binary accepts at most one positional argument. Any unknown argument, flag form for validate, or extra argument exits with code 1 immediately without starting the daemon or unlinking the live socket.

| Command | Behavior | Exit codes |
| :--- | :--- | :--- |
| go-notifier | Starts the daemon using compiled-in config and socket paths. | 0 clean stop, 1 error |
| go-notifier validate | Validates the secret JSON file and environment settings offline, logging non-secret counts and flags only. | 0 valid, 1 invalid |
| go-notifier healthcheck | Probes GET /healthz over the Unix socket (also accepts -healthcheck and --healthcheck). | 0 healthy, 1 unhealthy |

---

## Configuration

Secrets and non-secret runtime settings are strictly separated with no overlap.

### Secret JSON (/run/secrets/notifier_config)

Every value in this file is treated as a secret. The file must be a regular file, at most 1 MiB, with no group-write or world permissions (mode 0440 or 0600). Decoding is strict: unknown fields, duplicate keys, case mismatches, invalid UTF-8, and trailing tokens are rejected.

See [notifier.config.json.example](notifier.config.json.example) for a complete example.

#### smtp (required)

- Primary account (required): host, port (25, 465, or 587), mail, and password.
- Backup account (optional): same four fields; if present, all four must be valid and non-empty. Used when primary fails within the 12-second dispatch deadline, which is split between primary and backup.

#### channels (optional)

Map of named messenger channels. Omitting it runs SMTP-only. Keys use lowercase letters, digits, hyphens, and underscores (starting with a letter or digit) and cannot be named smtp. Fields belonging to another channel type are rejected. Unused entries are allowed so routes can be paused without deleting credentials.

| Type | Required | Optional |
| :--- | :--- | :--- |
| telegram | bot_token, chat_id | — |
| matrix | url (HTTPS default), room_id (starts with !), access_token | allow_insecure_http |
| ntfy | url (HTTPS default), topic | token, allow_insecure_http |

#### routing (required for messenger delivery)

Optional for SMTP-only setups. Maps normalized bare email addresses to messenger channels:

- emails (non-empty): bare addresses only; display-name wrappers are rejected. Lowercased and trimmed, with duplicates rejected within and across groups.
- rules (optional): evaluated in order per group; first matching subject_match regular expression wins. Each rule requires a non-empty pattern, non-empty unique channel names, and an optional attachments flag.
- default (optional): fallback target when no rule matches. Each group must define rules, default, or both.

If a message matches multiple groups, every matched group is evaluated independently using its first matching rule (or its default target if no rule matches). Matched channels are merged without duplicates, and attachments are sent to a channel if any matched group enables them for it.

### Environment variables (notifier.env)

Non-secret operational settings only (see [notifier.env.example](notifier.env.example)):

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| SITE_NAME | WordPress Site | Subject prefix for messenger notifications. Falls back to SITE_USER, then SERVER_NAME. |
| SMTP_FROM_NAME | empty | Display name for outbound From headers on both primary and backup SMTP accounts. |
| NOTIFY_LOG_LEVEL | info | Log level: debug, info, warn, or error. |
| NOTIFY_RATE_LIMIT_PER_MINUTE | 10 | Token-bucket refill rate (0 disables rate limiting). |
| NOTIFY_BURST | 5 | Token-bucket burst capacity. |
| NOTIFY_MAX_ATTACHMENT_SIZE_MB | 10 | Max decoded size per attachment in MB (0 disables the per-attachment check; the 16 MiB to 64 MiB HTTP body limit still applies). |

---

## Deployment

This service is deployed as part of the [wordpress-docker](https://github.com/webstudiobond/wordpress-docker) stack. Follow the deployment instructions in that repository for host account setup, permissions, Compose integration, and secret isolation.

The docker-compose.yaml in this repository is a reference service definition only.

---

## Development

See [DEVELOPMENT.md](DEVELOPMENT.md).
