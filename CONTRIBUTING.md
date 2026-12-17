# Contributing

Thanks for improving WML Update.

By participating, you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Before you start

- Search existing issues and pull requests.
- For a security issue, follow [SECURITY.md](SECURITY.md); do not open a public
  issue.
- For a new update source or install strategy, open an issue with the failure
  modes and rollback semantics first. These are trust-boundary changes.

## Development

Requires Go 1.26+.

```bash
make test
make check
make build
```

`make check` runs gofmt, tests and `go vet`. The release build is CGO-free and
cross-compiles to Windows, macOS and Linux.

## Expectations

- Keep the JSON event protocol and error codes stable; add fields, do not
  repurpose existing ones.
- Treat archives, manifests, asset URLs and API inputs as untrusted.
- Every install path needs crash recovery and a rollback story, or an explicit
  documented limitation.
- Add tests for traversal, symlinks, truncated downloads, signature failures and
  interrupted transactions where relevant.
- Update docs, schemas and examples when behavior changes.
- Avoid new dependencies unless the standard library cannot do the job safely.

## Release process

Releases are built by GoReleaser from annotated SemVer tags:

```bash
git tag -a v0.2.0 -m "v0.2.0"
git push origin v0.2.0
```

The Release workflow requires the tagged commit to be on `main`. Stable tags
publish a normal GitHub release; prerelease tags such as `v1.3.0-rc.1` publish a
GitHub prerelease and docs without moving `latest`. Nightly prereleases are
created by the Nightly workflow, which rejects existing tags and validates the
base version.

The release workflow produces Windows/macOS/Linux archives, deb/rpm/apk
packages, and `checksums.txt`. Publication fails closed when signing is missing:

1. Set the repository variable `WML_SIGNING_ENABLED` to `true`.
2. Set the repository secret `WML_SIGNING_KEY` to the PKCS#8 PEM contents of the
   release Ed25519 private key.
3. Distribute the matching public key with client configurations.

The publish workflow signs `checksums.txt`, verifies the signature and all
published assets, and runs a clean consumer `go get` build before marking the
release public. Never put the private key in the repository or an artifact.

## This project's own nightly channel

The repository includes `.github/workflows/nightly.yml`. On its daily schedule
(or a manual `workflow_dispatch`) it:

1. verifies formatting, `go vet`, tests, the race detector, the playground and a
   GoReleaser snapshot build;
2. derives the next minor from the newest reachable stable tag, e.g. stable
   `v1.3.0` becomes base `v1.4.0`; a manual base must be at or above the latest
   stable tag;
3. tags the tested `main` commit as
   `vX.Y.0-nightly.YYYYMMDD.<run-number>.<attempt>`;
4. builds through the shared publish workflow as a GitHub prerelease draft,
   signs `checksums.txt` (failing closed when signing is not configured),
   verifies the published signature and assets, and only then makes the
   prerelease public.

Nightly tags are valid SemVer prereleases. Stable clients ignore them; a nightly
client opts in explicitly. Neither the Nightly nor the Release workflow deploys
docs for nightly tags; `latest` remains the newest stable release.

The workflow does not create a new stable release or move `latest`. Stable
releases stay deliberate, annotated tags.

## Documentation deployment

The public homepage lives in `website/`. The manual uses the user-facing
pages in `docs/`. Keep repository-only material (testing, architecture, ADRs,
roadmap, release operations) in `exclude_docs` in `mkdocs.yml`, not just out
of the navigation: excluded documents must also stay out of search.

`scripts/assemble-site.py` assembles the Cloudflare output after mike runs.
It replaces the root redirect with the independent homepage, using the stable
version from `versions.json`. The numbered archives are not modified.


Documentation is built with MkDocs Material and `mike` and versioned in the
`gh-pages` branch. The Docs and Release workflows then deploy the `gh-pages`
tree to Cloudflare Pages (project `wml-update-docs`, custom domain
`wml.yxxbc.bid`) with `wrangler`.

Configure these repository secrets before the first deployment:

1. `CLOUDFLARE_API_TOKEN`: API token with Account / Cloudflare Pages: Edit
   permission for this account.
2. `CLOUDFLARE_ACCOUNT_ID`: Cloudflare account ID.

Create the Pages project once with production branch `main`:

```bash
wrangler pages project create wml-update-docs --production-branch=main
```

Add `wml.yxxbc.bid` as a custom domain on the Pages project in the Cloudflare
dashboard; Pages manages the DNS record. The old GitHub Pages address is not the
canonical documentation host.

## Commits and pull requests

- Keep changes focused and explain the why in the commit body.
- Include the platform(s) you tested.
- Describe security implications and migration notes.
- Run `make check` before pushing.
- Do not commit signing keys, generated binaries, state directories or local
  update artifacts.

## License

By contributing, you agree your contribution is licensed under the Apache
License 2.0 and that you have the right to submit it.
