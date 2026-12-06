# Optional delta updates

Delta updates are off by default. For the Go SDK, set:

```go
cfg.Security.PublicKey = pinnedEd25519PublicKey
cfg.Download.EnableDelta = true
```

For CLI or sidecar configuration, use `"download": {"enable_delta": true}`
with a pinned Ed25519 key and a signed static feed. GitHub Releases may host
the files; the client must read them through a static manifest URL for deltas.
Ordinary checks never fetch delta metadata.

## Publish a direct patch

Build patches from the exact immutable artifacts originally published and the
final new artifact. This patches shipped bytes, not the running process or an
unpacked installation. Prefer two or three previous stable releases (for
example, 1.0.0 directly to 1.2.0), not every historical pair.

```sh
wml-update delta --base app-1.0.0-linux-amd64.tar.gz \
  --target app-1.2.0-linux-amd64.tar.gz --from 1.0.0 \
  --out app-1.0.0-to-1.2.0-linux-amd64.delta \
  --url app-1.0.0-to-1.2.0-linux-amd64.delta > delta-entry.json
```

The command outputs a JSON entry, or `null` if the patch does not save at
least 25% of the target's bytes. It does not create a patch file in that case.
Collect up to 64 non-null entries across platform artifacts into the separate
`manifest.json.deltas.json` beside the corresponding static feed:

```sh
jq -s '{schema_version:1,app_id:"com.example.app",channel:"stable",version:"1.2.0",
        entries:map(select(. != null))}' delta-entry.json > manifest.json.deltas.json
wml-update sign manifest.json.deltas.json --key /secure/updater-private.pem
```

Upload the full and delta artifacts before the corresponding manifests and
signatures. Keep the ordinary v1 manifest unchanged: older SDKs can continue to
download the full artifact. Sidecar metadata is optional and is checked against
the exact selected application, channel, version and artifact hash.

The client needs the original base artifact in this updater's download cache;
a manually installed version without that cache uses the full package. A
missing or corrupt base, unsigned or stale index, missing or corrupt patch,
unsupported codec, or reconstruction failure falls back to the same verified
full artifact. The sidecar download has a short budget; at most one patch is
attempted. The rebuilt artifact must match the pinned size and SHA-256 before
the existing installation code sees it. Installer and rollback semantics do
not change. In particular, an external installer owns its own rollback.

Use reproducible packaging and benchmark real artifacts. Compressed or
repacked artifacts may produce large deltas, even for small source changes.
