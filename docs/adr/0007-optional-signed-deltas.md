# ADR 0007: Optional signed deltas for static feeds

- Status: accepted
- Date: 2026-12-07

## Context

Most updates replace a whole artifact, which is simple and always safe but can
wear bandwidth for applications with frequent releases and modest changes.
Allowing a source or mirror to supply arbitrary patches would widen the trust
boundary and create a second artifact path that could bypass normal
verification.

## Decision

- Keep full-artifact downloads as the default and the guaranteed fallback.
- Enable delta reconstruction only by explicit configuration
  (`download.enable_delta`) with a pinned Ed25519 public key and a signed static
  manifest feed.
- Publish `manifest.json.deltas.json` and its detached `.sig` beside the static
  feed. Verify the index over exact bytes with the same public key before
  parsing, and bind it to the exact `app_id`, `channel` and manifest version.
- Bind each entry to the current version, cached base SHA-256, target artifact
  SHA-256 and patch SHA-256/size. Only attempt a patch when the base artifact is
  already in the updater download cache, the declared savings meet the 25%
  threshold, and the patch host keeps the source headers only when it matches
  the manifest host.
- Attempt at most one patch under a short metadata budget. Verify the
  reconstructed bytes against the target size and SHA-256 before they reach the
  installation path. Missing, stale, unsigned, corrupt or unsupported deltas
  fall back to the verified full artifact.
- Do not change installer, backup, rollback or journal semantics.

## Consequences

- Frequent-release feeds can save bandwidth without changing the trust anchor
  or weakening full-artifact verification.
- Clients without the exact cached base download the full artifact.
- Delta support remains static-feed only; GitHub Releases still use full
  artifacts unless served through a signed static manifest.
