# Go vs Rust benchmark for WML Update core operations

Same-functionality benchmark implementations in Go and Rust covering update
engine primitives. Both programs are stdlib/standard ecosystem code, compiled
for Linux amd64 and executed on the LAN host mentioned below.

## Cases

| Case | Workload |
| --- | --- |
| `sha256` | 64 MiB deterministic buffer × 5 rounds |
| `json_parse` | 50-asset manifest × 20,000 parses into typed structs |
| `ndjson_parse` | 200 sidecar event lines × 1,000 passes |
| `file_copy` | 64 MiB copy × 3, explicit 64 KiB buffer loop |
| `archive_extract` | tar.gz with 400 × 4 KiB files × 3 extractions |
| `http_check` | loopback HTTP manifest + 1 MiB artifact download + SHA-256 verify + atomic rename × 30 |
| `parallel_hash` | 128 MiB split across 4 workers × 3 rounds |

Each run is a separate process so peak RSS (`VmHWM`) is per case. The runner
records the median of 3 repetitions after one warm-up pass per case.

## Layout

- `go/` — Go implementation (`crypto/sha256`, `encoding/json`, `net/http`, `archive/tar`, `compress/gzip`)
- `rust/` — Rust implementation (`sha2`, `serde_json`, `flate2`, `tar`, hand-rolled loopback HTTP/1.1)
- `remote_runner.py` — executes the binaries on the target host and writes raw JSON
- `run.py` — builds both for `linux/amd64`, ships them, runs the suite, renders the HTML/Markdown report and serves it on the target host
- `results/raw.json` — raw per-repetition measurements
- `report.html` / `REPORT.md` — rendered report

## Reproduce

```bash
SSHPASS='<ssh password>' BENCH_SSH_HOST='<lan host>' BENCH_SSH_USER='<user>' \
  python3 bench/go-vs-rust/run.py
python3 bench/go-vs-rust/run.py --local   # run on this machine, no SSH/server
```

Local mode writes `results/local-raw.json`, `report-local.html` and
`REPORT-local.md` without touching the LAN host.

Optional environment overrides: `BENCH_SSH_HOST` and `BENCH_SSH_USER` are
required for remote mode; `BENCH_HTTP_PORT` defaults to `8790`. The password is
read by `sshpass -e` and is not stored in this repository.

The report is published at `http://<lan-host>:8790/` from `~/wml-bench` on the
target host, served by `python3 -m http.server`. Stop it with:

```bash
ssh <user>@<lan-host> 'kill $(cat ~/wml-bench/server.pid)'
```

## Notes

- Go builds with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath`;
  Rust builds with `cargo build --release --target x86_64-unknown-linux-gnu`
  (LTO, `codegen-units=1`, stripped).
- Results are single-host, loopback, local-disk measurements; they are not a
  cross-platform certification. The target host is an Intel Celeron J1900
  (4 cores, 3.3 GiB RAM, Linux Mint), which lacks SHA-NI, so hashing numbers
  reflect its CPU rather than modern desktop CPUs.
