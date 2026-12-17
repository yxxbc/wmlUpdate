# Example configurations

- `github.json` — GitHub Releases with signed checksums, per-platform install
  paths, OS allowlist and automatic ownership detection (since v1.4.0).
- `github-beta.json` — GitHub beta, RC and final releases only (since v1.3.0).
- `self-hosted.json` — a signed static manifest with an optional bearer header.
- `chain.json` — GitHub plus static mirrors with asset template failover, proxy
  placeholder and macOS metadata options.
- `newest.json` — concurrent discovery across GitHub and independent mirrors.
- `mirrors.json` — health-scored adaptive GitHub/static mirror pool with cooldown
  and recovery.
- `adapters.json` — optional external package-manager adapter (`manager_adapters`)
  with a managed owner and absolute adapter executable.
- `publish.json` — input to `wml-update publish`.

These are templates. Replace the app ID, repository, URLs, paths, public key and
asset names. Use absolute config paths in production. `current_version` is a
fallback; pass `--current-version` from the running app.
