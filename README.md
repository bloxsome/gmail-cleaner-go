# Gmail Cleaner (Go)

A fast, privacy-focused, single-binary local web application for bulk Gmail cleanup—unsubscribing from newsletters, bulk deleting by sender, archiving, labeling, marking read/important, and exporting email metadata to CSV.

Everything runs locally on your machine with embedded web assets (`//go:embed`) and minimal OAuth scopes (`gmail.readonly` and `gmail.modify`).

## Features

- **Bulk Unsubscribe**: Scans `List-Unsubscribe` and `List-Unsubscribe-Post` headers for unsubscribe links with RFC 8058 one-click POST support and SSRF-safe URL validation.
- **Bulk Delete & Sender Scan**: Groups emails by sender with counts, sizes, and date ranges for single-sender or multi-sender deletion (moves to Trash).
- **Mark Read / Archive / Mark Important**: Bulk inbox triage with Gmail query filters (`older_than`, date range, `larger_than`, `category`, `sender`, `label`).
- **Label Management**: Create, delete, apply, and remove Gmail labels across selected senders.
- **CSV Export**: Download email backups for selected senders as UTF-8 CSV (formula-like cells starting with `=`, `+`, `-`, `@` are prefixed with `'` to mitigate spreadsheet formula injection; exported email content should still be treated as untrusted).
- **Single Static Binary**: Zero runtime dependencies; HTML, CSS, and JS assets are embedded directly into the binary.

## Prerequisites & OAuth Setup

1. Open [Google Cloud Console](https://console.cloud.google.com/).
2. Create a project and enable the **Gmail API**.
3. Configure the OAuth consent screen (External, add your Gmail address as a Test User).
4. Create **OAuth 2.0 Client ID** credentials of type **Desktop app**.
5. Download the JSON file, rename it to `credentials.json`, and place it in the project root (or pass its JSON contents via the `GOOGLE_CREDENTIALS` environment variable).

## Quick Start (Single Binary)

Install directly with Go:

```bash
go install github.com/bloxsome/gmail-cleaner-go/cmd/gmail-cleaner@latest
gmail-cleaner
```

Or build from source:

```bash
git clone https://github.com/bloxsome/gmail-cleaner-go.git
cd gmail-cleaner-go

# Build
go build -o gmail-cleaner ./cmd/gmail-cleaner

# Run (opens http://localhost:8766 automatically)
./gmail-cleaner
```

## Docker

```bash
# Place credentials.json in the repo root, then:
docker compose up --build
```

Open `http://localhost:8766`. When running in Docker, `WEB_AUTH=true` is enabled so OAuth callbacks work over port `8767` and `token.json` is persisted in `./data/token.json`.

## Environment Variables

| Variable | Default | Description |
| --- | --- | --- |
| `BIND_HOST` | `127.0.0.1` | Web UI / API bind address (`127.0.0.1` loopback-only by default; remote binds require `AUTH_TOKEN`) |
| `PORT` | `8766` | Web UI / API listen port (setting this disables auto-opening the browser) |
| `AUTH_TOKEN` | *(unset)* | Optional bearer/login token required for authenticated remote access |
| `ALLOWED_HOSTS` | *(unset)* | Optional comma-separated additional `Host` header values permitted (DNS-rebinding protection) |
| `OAUTH_PORT` | `8767` | Local OAuth callback server listen port |
| `OAUTH_EXTERNAL_PORT` | *(same as `OAUTH_PORT`)* | External port used in the OAuth redirect URI (useful behind port mapping) |
| `OAUTH_HOST` | `localhost` | Hostname used in the OAuth redirect URI |
| `WEB_AUTH` | `false` | Set `true` for Docker/headless mode (binds OAuth callback to `0.0.0.0`) |
| `CREDENTIALS_FILE` | `credentials.json` | Path to Google OAuth client credentials JSON |
| `GOOGLE_CREDENTIALS` | *(unset)* | Raw JSON string of OAuth credentials (alternative to `credentials.json`) |
| `TOKEN_FILE` | `token.json` | Path to store OAuth tokens (automatically contained in `/app/data` in Docker) |
| `APP_NAME` | `Gmail Cleaner` | Display name printed on startup |
| `APP_VERSION` | `1.0.0` | Version string used for static asset cache busting |

## Development

```bash
go vet ./...
go test -race -cover ./...
go build ./...
```

## License

MIT License — see [LICENSE](LICENSE). Frontend assets originally adapted from [Gururagavendra/gmail-cleaner](https://github.com/Gururagavendra/gmail-cleaner).
