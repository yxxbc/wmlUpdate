# WML Identity (design draft)

!!! warning "Concept design only"
    Brand naming is confirmed. The technical content of WML Identity is still a
    concept design: it is **not implemented**, is not a dependency of WML Update,
    and does not change the update protocol, SDK API or manifest behavior. Local
    key tooling only gained additive fingerprint and permission diagnostics.
    The full design record is available in [中文 design draft](zh/identity.md).

WML Identity is a future, optional local identity and trust management design.
It should let an individual developer create, sign with, back up and recover
their software identity on one computer, without requiring a cloud account,
Passkey, second device, paid KMS, team, or always-online server.

## Naming

| Layer | Name | Status |
| --- | --- | --- |
| Project brand | **WML** | Originated as Windows/macOS/Linux initials; now an independent brand, confirmed |
| Current product | **WML Update** | Existing core product |
| Future identity subsystem | **WML Identity** | Concept documentation only |
| Identity recovery | Identity Recovery | Capability inside WML Identity, not a separate product |
| Trust verification | Trust | Architectural concept |
| Address continuity | Continuity | Architectural concept |

`WML` originated as the initials of Windows, macOS and Linux and is now used as
an independent open-source brand name for cross-platform maintenance and update
tooling. It is **not limited** to those platforms or to Go: WML Update was born
in Go and reaches other languages through the Go SDK, release CLI, sidecar
NDJSON, loopback HTTP API and adapters, with more languages continuing to be
added. No backronym should be invented; the brand's meaning comes from the
project's products, design and community.

`WML Update` is the current core product; repository name, Go module path
(`github.com/yxxbc/wmlUpdate`) and package name (`wmlupdate`) stay unchanged for
compatibility.

## Single-device-first boundaries

The default user may have one computer, local disk, no cloud server, no second
device, no hardware key, no team and unreliable or no network. That is a normal
use case, not a degraded mode.

Not planned for this stage:

- mandatory accounts, login services or branding as an update "platform";
- mandatory Passkey, OIDC, cloud KMS, Vault, HSM or hardware key;
- mandatory second device, trusted contacts or 2-of-3 multisig thresholds;
- an always-online Identity Server or background daemon;
- blockchain/token identities or centralized private-key custody;
- automatic discovery/migration protocols that replace the client's trust root.

CLI and SDK operations remain local. Verification of updates never requires
contacting an Identity service.

## Local signing key model

The minimum model is one local Ed25519 signing key, its public verification key,
a clear purpose statement and an optional encrypted backup. Roles such as Root,
Timestamp, Recovery or Device are future ideas; do not rename the existing
release key as a TUF Root Key without following TUF role and rotation rules.

What exists today (L0) is already enough for local signing and offline client
verification:

- `wml-update keygen --out-dir keys` creates `signing-key.pem` (mode `0600`)
  and `signing-key.pub.pem`, prints the SHA-256 public-key fingerprint and a
  local-only (`L0`) recovery reminder;
- `sign` and `publish` use that key; on POSIX systems they warn when the private
  key file is readable or writable by group or others;
- clients configure `security.public_key_file` (or inline `public_key`) and
  verify manifests/signatures locally without any network account.

If the operating system offers suitable secure storage, use it; otherwise a
permission-restricted local key file is supported, with its weaker protection
stated honestly.

## Recovery levels

| Level | Condition | Recovers | Does not guarantee |
| --- | --- | --- | --- |
| **L0** Local use | One computer, local key | Normal signing and updates | Loss of the device and key |
| **L1** Local backup | Encrypted backup on the same computer | Accidental deletion or reinstall | Whole disk/device loss |
| **L2** Offline backup | User-chosen external medium or separate location | Device failure by importing the backup | Loss of both backup and passphrase |
| **L3** Optional remote backup | User-chosen cloud drive, server or KMS | Cross-device/offsite recovery | Provider outage or account loss |

L0 is mandatory to support; L1 is a low-cost enhancement; L2 and L3 are always
optional. There is no honest way to recover a private key after the device and
all copies of the key are gone, or when the backup passphrase is forgotten.
Recovery of a new identity is not the same as recovery of the old private key:
future trust replacement needs authorization from the previous trust chain,
pre-saved recovery material or an explicit client-supported migration flow.

This stage does **not** define an encrypted backup file format. Using a mature
password KDF (for example Argon2id) and format/parameter migration needs a
separate design and cross-platform review; do not invent a custom crypto format.

## Optional future enhancements

Passkey, second device, external offline backup, cloud KMS, self-hosted Vault,
threshold multisignature and OIDC are optional enhancements only. None may
become a minimum requirement or a hidden prerequisite for normal updates.

## Service address continuity

A long-term goal is to let installed clients safely find a moved repository,
organization or update host. That must not use implicit discovery or an
unauthenticated redirect: the old trust chain must sign migration metadata
including a continuity/version counter, and clients must verify the signature,
version and counter before adopting a new address. Mirrors may change
availability only, never software identity, release version or hashes. No new
discovery protocol or manifest field is added in this stage.

## Current boundary and non-goals

Already available in WML Update v1.4.0: the Go SDK, CLI/Sidecar, Windows/macOS/
Linux updates, GitHub Releases and static manifests, SHA-256 verification,
Ed25519 signatures, resumable downloads, transactional installs, recovery and
rollback.

Explicitly not required by this design doc: Identity login service, Passkey or
OIDC, multisig Root, cloud key management, automatic identity recovery,
cross-provider migration or a new client discovery protocol.

## Decision record

| Decision | Current choice | Status |
| --- | --- | --- |
| Brand | WML | Originated as Windows/macOS/Linux initials; now independent beyond platforms and Go, confirmed |
| Current product | WML Update | Unchanged |
| WML brand definition | Originated as Windows/macOS/Linux initials; now independent and not limited to those platforms or Go | Confirmed |
| Future identity name | WML Identity | Documentation only |
| Recovery naming | Identity Recovery (internal capability) | Documentation only |
| Default deployment | Single device, local-first | Recommended |
| Cloud services | Fully optional | Recommended |
| Passkey / multisig | Optional / not in base | Recommended |
| Current implementation | No SDK/CLI behavior change | Deliberate |

See the [Chinese design draft](zh/identity.md) for the complete terminology,
revision record and diagrams, and [security](security.md) / [self-hosting](self-hosting.md)
for the existing signing and verification model this design builds on.
