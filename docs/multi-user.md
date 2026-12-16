# Multi-user web server

`cmd/endmin-web --oidc-issuer <issuer>` replaces the single-user server with a multi-tenant SaaS front end. endmin-cli implements the Relying Party side of OpenID Connect (authorization code with PKCE S256, state and nonce, ID token, UserInfo, refresh, RP-initiated logout, back-channel and front-channel logout) and never stores passwords.

Required provider URIs, relative to `--external-url`:

- Redirect URI: `/auth/callback`
- Post-logout redirect URI: `/signed-out`
- Back-channel logout URI: `/auth/backchannel-logout` (POST, `logout_token` form field)
- Front-channel logout URI: `/auth/frontchannel-logout` (GET, `iss` and `sid` query parameters)

Flags: `--oidc-issuer`, `--oidc-client-id`, `--oidc-client-secret-file` (or `ENDMIN_OIDC_CLIENT_SECRET`; there is deliberately no plain secret flag), `--external-url`, `--oidc-scopes`, `--oidc-username-claim`, `--oidc-admin-claim`, `--oidc-admin-values`, `--oidc-allowed-claim`, `--oidc-allowed-values`, `--oidc-client-auth`, `--oidc-prompt`, `--oidc-max-age`, `--oidc-acr-values`, `--data-dir`, `--antigravity own|shared|off`, `--antigravity-client-id` (or `ENDMIN_ANTIGRAVITY_CLIENT_ID`), `--antigravity-client-secret-file` (or `ENDMIN_ANTIGRAVITY_CLIENT_SECRET`), `--provider-allow-cidr` (repeatable, or `ENDMIN_PROVIDER_ALLOW_CIDR`), `--secure-cookies` (default true for an https external URL) and `--session-ttl` (default 168h). The settings store still supplies `web.addr`, `log.level`, `web.max_runs` and `agy.path`.

Identity is `issuer` plus `subject`, hashed to the user id. The username comes from `--oidc-username-claim` (default `preferred_username`), then `email`, then `sub`. With an admin claim configured, admin access is claim-driven; without one the first user becomes an administrator and the last cannot be demoted. An allowed claim gates login.

Tenant layout under `<data-dir>` (mode 0700, default `<agent-dir>/tenants`):

```
<data-dir>/accounts.db
<data-dir>/oidc-cookie.key
<data-dir>/users/<user-id>/agent
<data-dir>/users/<user-id>/workspace
<data-dir>/users/<user-id>/home
```

Each tenant gets its own settings database, so model keys and secrets are per user. Tenant subprocesses start from `core.MinimalEnv()` plus HOME/XDG from the tenant home, so operator environment and keys are never inherited.

Antigravity modes: `own` (default) gives each user their own tenant home and agy login; `shared` lets administrators use the operator's existing login, and every other user falls back to `own`; `off` removes the transport entirely, filters Antigravity models out of every catalog and leaves `api` providers.

Provider egress guard: tenant LLM traffic is dialled through a client that refuses loopback, private, link-local (including cloud metadata), CGNAT and multicast targets at connect time, refuses redirects and ignores `HTTP(S)_PROXY`. `--provider-allow-cidr` accepts CIDR prefixes or bare IPs tenants may reach, and a provider `baseURL` that resolves to a blocked address is rejected when the model is saved.

Isolation limits: tenants run under the same OS UID. File tools, browsing and the working directory are confined to the tenant workspace and subprocess environments are scrubbed, but model-issued shell commands are not OS-sandboxed and remain reachable as the operator's user, and the agent web-fetch tool (`fetch_content`) is not yet egress-guarded. Run each tenant under its own UID or in a container if tenants are mutually untrusted, and terminate TLS in front of the service.
