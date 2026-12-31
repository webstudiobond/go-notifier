# Development Guide

Local build, test, and verification workflows for go-notifier.

## Prerequisites

- Git
- Go 1.27.5+
- GNU Make
- Docker and Docker Compose
- golangci-lint
- govulncheck
- trivy
- hadolint
- gitleaks

## Setup

```bash
git clone https://github.com/webstudiobond/go-notifier
cd go-notifier
```

## Verification targets

All quality and security gates live in the Makefile and match CI:

| Target | Purpose |
| :--- | :--- |
| make check | Checks gofmt formatting, runs golangci-lint, and builds all packages. |
| make test | Runs unit tests with the race detector enabled. |
| make coverage | Writes coverage.out and prints per-function coverage. |
| make vulncheck | Runs govulncheck across the module. |
| make trivy | Scans the repository filesystem for CRITICAL and HIGH issues. |
| make docker-lint | Lints the Dockerfile with hadolint. |
| make secrets-scan | Runs gitleaks against the working tree. |
| make verify | Runs check, test, vulncheck, trivy, docker-lint, and secrets-scan. |
| make clean | Removes coverage artifacts and .gocache. |

Run make verify before opening a pull request or tagging a release.

## Builds

Local static binary:

```bash
CGO_ENABLED=0 go build \
  -ldflags="-s -w -X 'main.Version=dev'" \
  -trimpath \
  -o bin/go-notifier \
  ./cmd/go-notifier
```

Cross-compilation for Linux targets:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -ldflags="-s -w -X 'main.Version=0.5.0'" \
  -trimpath \
  -o bin/go-notifier-linux-amd64 \
  ./cmd/go-notifier

CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -ldflags="-s -w -X 'main.Version=0.5.0'" \
  -trimpath \
  -o bin/go-notifier-linux-arm64 \
  ./cmd/go-notifier
```

Container image:

```bash
docker build -t go-notifier:dev .
```

## Validation and smoke testing

Production paths are compiled-in constants with no environment overrides.

Validate a configuration inside the running container before restarting it:

```bash
docker compose exec notifier /usr/bin/go-notifier validate
```

Check liveness over the Unix socket:

```bash
docker compose exec notifier /usr/bin/go-notifier healthcheck
```

For local verification without touching host paths under /run/secrets or /var/run/sockets, run the race-enabled unit test suite; tests pass temporary file paths directly into the config loader and HTTP server.

## Conventions

- Keep secrets (SMTP accounts, messenger credentials, URLs, room and chat IDs, topics, and routed emails) in the secret JSON file; keep operational settings in environment variables.
- Keep golangci-lint clean without suppression directives.
- Use fake data and reserved example domains (example.com, example.org, example.net, .example) in all tests and examples.
- Do not log secrets, upstream error bodies, or recipient email addresses outside debug level.
