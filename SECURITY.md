# Security Policy

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues, pull requests, or community chat groups.**

If you discover a security issue in `cc-stand`, report it privately via GitHub Security Advisories:

- <https://github.com/alibaba/cc-stand/security/advisories/new>

When reporting, please include:

- Affected `cc-stand` version (`cc-stand --version`) or commit SHA
- Steps to reproduce or a minimal proof of concept
- Potential impact (e.g., unapproved IM send, credential exposure, unauthenticated local/network access)

We aim to acknowledge new security reports within **3 business days** and provide an initial assessment and remediation plan promptly thereafter.

## Sensitive Data Hygiene

`cc-stand` interacts with personal DingTalk workflows and local AI Agent CLIs. In bug reports, PRs, logs, and screenshots, **never include**:

- DWS tokens, cookies, or raw `dws auth` outputs
- Private DM/group message payloads or internal contact identifiers
- OpenAI / Anthropic / Qoder / other Agent API keys or bearer tokens (`a2a.auth_token`)

By design, `cc-stand` delegates login and token storage to the official `dws` CLI and never copies or persists DWS tokens.

## Supported Versions

Security fixes are applied to the latest release line (`v3.1.x` / `main`).
