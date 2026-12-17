# WML Integration Ecosystem

Official language adapters plus the machine-readable integration catalog.

- [`catalog.json`](catalog.json) — surfaces, adapters and community entries;
  validated by `go run ./cmd/wml-lab --suite ecosystem`.
- [`python/wml_update`](python/wml_update/__init__.py) — zero-dependency Python
  wrapper for NDJSON and the loopback HTTP/SSE API.
- [`node/wml-update.mjs`](node/wml-update.mjs) — zero-dependency ESM wrapper for
  the same protocols.
- [`rust`](rust/src/lib.rs) — zero-dependency Rust NDJSON supervisor;
  HTTP/SSE planned.
- [`ruby/wml_update.rb`](ruby/wml_update.rb) — zero-dependency Ruby wrapper for
  NDJSON and the loopback HTTP/SSE API.
- [`java/WmlUpdate.java`](java/WmlUpdate.java) — zero-dependency Java NDJSON
  supervisor; HTTP/SSE planned.
- [`deno/wml_update.mjs`](deno/wml_update.mjs) — zero-dependency Deno wrapper
  for NDJSON and the loopback HTTP/SSE API.
- [`perl/WmlUpdate.pm`](perl/WmlUpdate.pm) — zero-dependency Perl NDJSON
  supervisor; HTTP/SSE planned.
- [`swift/WmlUpdate.swift`](swift/WmlUpdate.swift) — zero-dependency Swift
  NDJSON supervisor; HTTP/SSE planned.
- [`csharp/WmlUpdate.cs`](csharp/WmlUpdate.cs) — zero-dependency C# NDJSON
  supervisor; HTTP/SSE planned.
- [`php/WmlUpdate.php`](php/WmlUpdate.php) — zero-dependency PHP NDJSON
  supervisor; HTTP/SSE planned.

See the [ecosystem guide](../docs/ecosystem.md) and the
[Chinese guide](../docs/zh/ecosystem.md). Adapters are verified against a real
`wml-update` binary; each directory's test file builds one when
`WML_UPDATE_BIN` is unset.

```bash
go build -o /tmp/wml-update ./cmd/wml-update
WML_UPDATE_BIN=/tmp/wml-update python3 -m unittest discover -s ecosystem/python -q
WML_UPDATE_BIN=/tmp/wml-update node ecosystem/node/test.mjs
WML_UPDATE_BIN=/tmp/wml-update cargo test --locked --manifest-path ecosystem/rust/Cargo.toml
WML_UPDATE_BIN=/tmp/wml-update ruby ecosystem/ruby/test_wml_update.rb
mkdir -p /tmp/wml-java && javac -d /tmp/wml-java ecosystem/java/WmlUpdate.java ecosystem/java/WmlUpdateTest.java \
  && WML_UPDATE_BIN=/tmp/wml-update java -cp /tmp/wml-java WmlUpdateTest
WML_UPDATE_BIN=/tmp/wml-update deno run --allow-run --allow-read --allow-write --allow-env --allow-net ecosystem/deno/test.mjs
WML_UPDATE_BIN=/tmp/wml-update perl ecosystem/perl/test_wml_update.pl
swiftc -swift-version 5 ecosystem/swift/WmlUpdate.swift ecosystem/swift/WmlUpdateTest.swift -o /tmp/wml-swift-test \
  && WML_UPDATE_BIN=/tmp/wml-update /tmp/wml-swift-test
WML_UPDATE_BIN=/tmp/wml-update dotnet run --project ecosystem/csharp/WmlUpdateTest.csproj -c Release
WML_UPDATE_BIN=/tmp/wml-update php ecosystem/php/test_wml_update.php
```

To list a community integration, open a pull request adding an entry under
`community` in `catalog.json`. Listings are not endorsements.
