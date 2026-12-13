# Operating the event server

The service exposes event payloads for at most 30 days. A cleanup pass runs at startup and every minute. Expired payloads are excluded from stream queries immediately. Account and routing records persist. The server receives no host directories, run output, commands or trigger files through the protocol. Secure PostgreSQL backups, WAL archives, reverse proxy logs, and any copies outside the service separately. Never log hook URLs or authorization headers.

## Deployment

Use a dedicated PostgreSQL database with a role that can create tables and indexes. From the repository root run `make build`. The server initializes its tables on startup. Deploy `bin/wireway-server` behind an HTTPS reverse proxy that preserves WebSocket upgrades, with a reachable public origin. Route requests unchanged, including webhook bodies. Keep the database on a private network. The defaults listen on loopback.

| Environment variable | Value |
| --- | --- |
| `DATABASE_URL` | PostgreSQL URL with the required TLS parameters |
| `WIREWAY_PUBLIC_URL` | External origin, such as `https://events.example.org` |
| `WIREWAY_LISTEN` | Optional listener, default `127.0.0.1:8090` |
| `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET` | OAuth credentials for the GitHub App used for device sign-in |
| `GITHUB_APP_ID`, `GITHUB_APP_SLUG` | Numeric app ID and URL slug |
| `GITHUB_PRIVATE_KEY_FILE` | Protected path to the App's PEM private key |
| `GITHUB_WEBHOOK_SECRET` | Strong random secret shared with the webhook sender |
| `LINEAR_CLIENT_ID`, `LINEAR_CLIENT_SECRET` | Linear OAuth credentials |
| `LINEAR_WEBHOOK_SECRET`, `LINEAR_APP_ID` | Linear signing secret and app actor ID |

Provide secrets through a service manager or secret store and keep them out of version control. Set the correct host `server` URL. The health endpoint is `GET /healthz`.

### GitHub App

Set the OAuth callback to `/auth/callback` on the public origin and the installation setup URL to `/auth/install`. Enable redirects after installation updates. Use `/webhooks/github` for webhook delivery. Subscribe to issues, pull requests, pull request reviews, issue comments and check suites. A failed check suite produces one event per distinct PR. If the suite has no PR, it produces a single event without a `pr` field. All events from the delivery share one retry check. Grant read access to these resources and metadata. Organization membership checks need member read access. Grant write access only for operations you explicitly intend installation tokens to perform.

The device flow starts at `POST /v1/device` and finishes with `POST /v1/device/poll`. A user explicitly enters a short-lived code at `/activate`. The OAuth callback checks the browser state cookie. Installing the app also requires the same account as the signed-in device, with personal ownership or active organization administrator membership. Connection verification inspects up to 100 installations returned by the provider. Provider OAuth tokens are discarded after verification. `POST /v1/token/github` checks the account's installation, verifies a requested owner and repository and returns an installation token. Omit the repository to request a token for the first connected installation.

### Linear

Set the callback to `/auth/callback` and configure your app's workspace webhook to deliver issue and comment events to `/webhooks/linear`. The connection requires a workspace administrator. The server reads viewer identity and organization ID during authorization. The webhook secret is checked over the original body. Forward both `Linear-Signature` and `Linear-Delivery` through the proxy. Mapped events without a delivery ID receive HTTP 400. The server deduplicates retries by workspace and delivery ID. The body’s `webhookId` identifies the webhook and can recur across many deliveries.

For comments, the server prefers the nested issue and author. If these are absent it reads the issue key from the event URL and the author from the actor. The issue and user IDs are the last fallback. An omitted issue title stays empty.

### Generic hooks and streams

Authenticated `POST /v1/hooks` takes `{"name":"deploy"}` and returns a unique secret URL. Only a digest of the secret is stored. Requests with the same `Idempotency-Key` on the same hook deduplicate. Without this key each POST is a new delivery. Wireway preserves JSON numbers through delivery, filtering and template rendering, including integer IDs above 2^53.

Hosts authenticate with a bearer token at `GET /v1/stream?after=N`. The server sends ordered `{"seq":n,"event":{...}}` messages and may first send `{"gap":true}`. Sequence counters are per account. The database transaction locks routing targets in stable order, then appends events and advances counters before commit. Multiple hosts connected to one account each receive the same events.

## Operations

Restrict inbound requests at the proxy, especially device challenges, hook creation and webhook body sizes. Configure connection limits appropriate to the number of hosts. The application caps HTTP bodies at 25 MiB. Monitor health checks, 401s, upstream API failures and database storage. Installation revocation and account offboarding require removing the corresponding `links` and `tokens` entries. The current server does not provide a management UI. Stop the server before changing schema versions and snapshot the database first. There are no production credentials or public endpoints bundled in the release.
