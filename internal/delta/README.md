# WML copy patch, version 1

This patch represents a single target artifact relative to a single base
artifact, not a chain of upgrades. The patch is an optimization: releases
keep a complete target artifact available. The builder may choose not to
publish patches that do not offer a substantial download reduction.

A patch starts with eight bytes: ASCII `WMLD`, then `01 00 00 00` (hex).
Next is a sequence of instructions with single-byte opcodes:

| Opcode | Operands | Result |
| --- | --- | --- |
| `00` | none | End of patch. Must be the last byte. |
| `01` | unsigned 64-bit offset, unsigned 64-bit length | Append bytes from that offset in the base artifact. |
| `02` | unsigned 64-bit length, then exactly that many bytes | Append those literal bytes. |

Integers are little-endian. Copy and literal lengths must be nonzero. Copy
ranges must lie inside the base. The decoder permits at most 1,048,576
non-end instructions and never writes past the expected target size. On
successful completion, the output must match the expected size and SHA-256.
The caller supplies these expectations from authenticated release metadata,
verifies the patch and previously cached base against their own digests, and
writes to a temporary artifact. No patch applies to a live installation.

The builder uses content-defined chunk boundaries to find moved content and
indexes at most 65,536 SHA-256 keys. Its choice of boundaries is intentionally
not part of the wire format. The decoder does not index or load either input
into memory, or contain a decompressor.
