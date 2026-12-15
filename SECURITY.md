# Security Policy

## Reporting a Vulnerability

Please report security vulnerabilities privately via [GitHub Security Advisories](https://github.com/Aether-Runtime/wireway/security/advisories/new) rather than opening a public issue.

Include a description of the issue, reproduction steps, and affected component (`wireway` CLI/daemon, `wireway serve`, or `server/`).

## Threat Model & Trust Boundaries

- **Wireway is not a sandbox.** Installed triggers execute commands as your local host user with access to your filesystem, network, credentials, and daemon socket. Review every trigger and helper script before installing it.
- **Untrusted event content & prompt injection.** Issue bodies, PR descriptions, and review comments come from external users and may contain prompt-injection payloads or shell metacharacters.
  - Wireway passes placeholders to commands through environment variables (never string-interpolating untrusted event text into shell code) and validates working directories against configured `roots`.
  - On shared repositories, restrict triggers with `"actor.name" = { is = "me" }` (and skip fork PRs via `"head.fork" = false`) so strangers cannot trigger local agent runs.
  - Use an isolated host or VM when running autonomous agents against untrusted repositories or pull requests.
- **Credential & secret handling.**
  - Keep `~/.config/wireway/secrets.toml` mode `0600`.
  - `wireway serve` stores generated tokens and webhook secrets in mode-`0600` SQLite state, prints newly generated secrets only once to an interactive terminal, and refuses `--no-auth` outside loopback or Tailscale addresses or whenever `--public-url` is set.
  - Multi-tenant hosted deployments (`server/`) never expose GitHub App webhook secrets to hosts.
