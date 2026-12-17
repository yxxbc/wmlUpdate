#!/usr/bin/env python3
"""Build, run on a LAN host, publish the Go vs Rust report and serve it over HTTP.

Environment:
  SSHPASS                 SSH password (read by sshpass -e; never stored here)
  BENCH_SSH_HOST          target host (required for remote mode)
  BENCH_SSH_USER          target user (required for remote mode)
  BENCH_HTTP_PORT         HTTP port to serve (default 8790)

Usage: python3 bench/go-vs-rust/run.py
"""
import argparse
import html
import json
import os
import shutil
import statistics
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parents[1]
DIST = ROOT / "dist"
HOST = os.environ.get("BENCH_SSH_HOST", "")
USER = os.environ.get("BENCH_SSH_USER", "")
PORT = os.environ.get("BENCH_HTTP_PORT", "8790")
REMOTE_DIR = "wml-bench"


def need_password():
    if not HOST or not USER:
        raise SystemExit("set BENCH_SSH_HOST and BENCH_SSH_USER for remote mode")
    if not os.environ.get("SSHPASS"):
        raise SystemExit("set SSHPASS to the SSH password")


def ssh_args():
    return [
        "sshpass", "-e", "ssh",
        "-o", "StrictHostKeyChecking=no",
        "-o", "ConnectTimeout=10",
        f"{USER}@{HOST}",
    ]


def scp_args():
    return ["sshpass", "-e", "scp", "-o", "StrictHostKeyChecking=no"]


def run(cmd, cwd=None, env=None, capture=False, check=True):
    print("+", " ".join(cmd), flush=True)
    result = subprocess.run(
        cmd, cwd=cwd, env=env, text=True,
        capture_output=capture, check=False,
    )
    if check and result.returncode != 0:
        sys.stderr.write(result.stdout or "")
        sys.stderr.write(result.stderr or "")
        raise SystemExit(f"command failed: {' '.join(cmd)}")
    return result


def ssh(command):
    return run(ssh_args() + [command], capture=True).stdout


def scp(local, remote):
    run(scp_args() + [str(local), f"{USER}@{HOST}:{remote}"])


def scp_download(remote, local):
    run(scp_args() + [f"{USER}@{HOST}:{remote}", str(local)])


def build(local=False):
    go_dir = ROOT / "go"
    rust_dir = ROOT / "rust"
    DIST.mkdir(exist_ok=True)
    suffix = "-local" if local else ""
    go_bin = DIST / f"wml-bench-go{suffix}"
    if local:
        run(["go", "build", "-trimpath", "-o", str(go_bin), "."], cwd=go_dir)
        run(["cargo", "build", "--release"], cwd=rust_dir)
        rust_src = rust_dir / "target" / "release" / "wml-bench-rust"
    else:
        env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0")
        run(["go", "build", "-trimpath", "-o", str(go_bin), "."], cwd=go_dir, env=env)
        run(
            ["cargo", "build", "--release", "--target", "x86_64-unknown-linux-gnu"],
            cwd=rust_dir,
        )
        rust_src = rust_dir / "target" / "x86_64-unknown-linux-gnu" / "release" / "wml-bench-rust"
    rust_bin = DIST / f"wml-bench-rust{suffix}"
    shutil.copy2(rust_src, rust_bin)
    return go_bin, rust_bin


def local_metadata(go_bin, rust_bin):
    go_version = run(["go", "version"], capture=True).stdout.strip()
    rustc_version = run(["rustc", "--version"], capture=True).stdout.strip()
    return {
        "go_version": go_version,
        "rustc_version": rustc_version,
        "go_binary_bytes": go_bin.stat().st_size,
        "rust_binary_bytes": rust_bin.stat().st_size,
    }


def collect(go_bin, rust_bin, meta):
    remote = f"{REMOTE_DIR}"
    ssh(
        f"mkdir -p ~/{remote}/bin ~/{remote}/results ~/{remote}/tmp && rm -rf ~/{remote}/tmp/*"
    )
    scp(go_bin, f"{remote}/bin/wml-bench-go")
    scp(rust_bin, f"{remote}/bin/wml-bench-rust")
    scp(ROOT / "remote_runner.py", f"{remote}/remote_runner.py")
    ssh(f"chmod +x ~/{remote}/bin/wml-bench-go ~/{remote}/bin/wml-bench-rust")
    out = ssh(
        f"python3 ~/{remote}/remote_runner.py "
        f"--go-bin ~/{remote}/bin/wml-bench-go "
        f"--rust-bin ~/{remote}/bin/wml-bench-rust "
        f"--workdir ~/{remote}/tmp "
        f"--out ~/{remote}/results/raw.json"
    )
    print(out.strip())
    local_raw = ROOT / "results" / "raw.json"
    local_raw.parent.mkdir(exist_ok=True)
    scp_download(f"{REMOTE_DIR}/results/raw.json", str(local_raw))
    payload = json.loads(Path(ROOT / "results" / "raw.json").read_text())
    payload["build"] = meta
    local_raw.write_text(json.dumps(payload, ensure_ascii=False, indent=2))
    return payload


def collect_local(go_bin, rust_bin, meta):
    local_raw = ROOT / "results" / "local-raw.json"
    local_raw.parent.mkdir(exist_ok=True)
    workdir = ROOT / "tmp-local"
    workdir.mkdir(exist_ok=True)
    run(
        [
            sys.executable, str(ROOT / "remote_runner.py"),
            "--go-bin", str(go_bin),
            "--rust-bin", str(rust_bin),
            "--workdir", str(workdir),
            "--out", str(local_raw),
        ],
        capture=True,
    )
    shutil.rmtree(workdir, ignore_errors=True)
    payload = json.loads(local_raw.read_text())
    payload["build"] = meta
    local_raw.write_text(json.dumps(payload, ensure_ascii=False, indent=2))
    return payload


CASE_META = {
    "sha256": ("SHA-256 校验", "64 MiB 数据 × 5 轮"),
    "json_parse": ("JSON 清单解析", "50 资源清单 × 20,000 次"),
    "ndjson_parse": ("NDJSON 事件解析", "200 行事件 × 1,000 轮"),
    "file_copy": ("文件缓冲拷贝", "64 MiB × 3 次，64 KiB 缓冲"),
    "archive_extract": ("tar.gz 归档解压", "400 个 4 KiB 文件 × 3 次"),
    "http_check": ("回环 HTTP 更新检查", "清单 + 1 MiB 下载 + SHA-256 + 原子替换 × 30"),
    "parallel_hash": ("并行哈希", "128 MiB / 4 线程 × 3 轮"),
}


def summarize(payload):
    rows = []
    for case in payload["cases"]:
        entry = {"case": case}
        for lang in ("go", "rust"):
            samples = [
                r for r in payload["results"]
                if r["case"] == case and r["language"] == lang
            ]
            entry[lang] = {
                "ms": statistics.median(s["elapsed_ms"] for s in samples),
                "rss_kb": statistics.median(s["peak_rss_kb"] for s in samples),
                "throughput": statistics.median(s["throughput_mb_s"] for s in samples),
                "samples": samples,
            }
        entry["ratio"] = entry["rust"]["ms"] / entry["go"]["ms"]
        rows.append(entry)
    return rows


def fmt_num(value, digits=1):
    return f"{value:,.{digits}f}"


def render_report(payload, rows):
    host = payload["host"]
    build = payload["build"]
    go_size = payload["binaries"]["go"]["bytes"]
    rust_size = payload["binaries"]["rust"]["bytes"]
    table_rows = []
    bars = []
    for row in rows:
        title, workload = CASE_META.get(row["case"], (row["case"], ""))
        go_ms, rust_ms = row["go"]["ms"], row["rust"]["ms"]
        faster = "Go" if go_ms < rust_ms else "Rust"
        speedup = max(go_ms, rust_ms) / max(min(go_ms, rust_ms), 1e-9)
        max_ms = max(go_ms, rust_ms)
        table_rows.append(f"""<tr>
<td><strong>{html.escape(title)}</strong><span class="sub">{html.escape(workload)}</span></td>
<td class="num">{fmt_num(go_ms, 2)}</td>
<td class="num">{fmt_num(rust_ms, 2)}</td>
<td class="num diff">{html.escape(faster)} ×{fmt_num(speedup, 2)}</td>
<td class="num">{fmt_num(row["go"]["throughput"], 0)}</td>
<td class="num">{fmt_num(row["rust"]["throughput"], 0)}</td>
<td class="num">{fmt_num(row["go"]["rss_kb"] / 1024, 1)}</td>
<td class="num">{fmt_num(row["rust"]["rss_kb"] / 1024, 1)}</td>
</tr>""")
        bars.append(f"""<div class="bar-row">
<div class="bar-label">{html.escape(title)}</div>
<div class="bar-track"><div class="bar go" style="width:{go_ms / max_ms * 100:.1f}%"><span>Go {fmt_num(go_ms, 1)} ms</span></div></div>
<div class="bar-track"><div class="bar rust" style="width:{rust_ms / max_ms * 100:.1f}%"><span>Rust {fmt_num(rust_ms, 1)} ms</span></div></div>
</div>""")

    generated = html.escape(payload["generated_at"])
    return f"""<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Go vs Rust · WML Update 核心操作性能对比</title>
<style>
:root {{ --bg:#0f1419; --panel:#171e26; --line:#2a3542; --fg:#e8eef5; --muted:#94a3b8; --go:#38bdf8; --rust:#f97316; }}
* {{ box-sizing:border-box; }}
body {{ margin:0; background:var(--bg); color:var(--fg); font:15px/1.6 -apple-system,"Segoe UI",Roboto,"Noto Sans SC",sans-serif; }}
main {{ max-width:1100px; margin:0 auto; padding:2rem 1.25rem 4rem; }}
h1 {{ font-size:1.9rem; margin:0 0 .35rem; }}
.lede {{ color:var(--muted); margin:0 0 1.25rem; }}
.meta {{ display:flex; flex-wrap:wrap; gap:.5rem; margin-bottom:1.5rem; }}
.chip {{ background:var(--panel); border:1px solid var(--line); border-radius:999px; padding:.2rem .7rem; color:var(--muted); font-size:.85rem; }}
section {{ background:var(--panel); border:1px solid var(--line); border-radius:14px; padding:1.25rem; margin:1.25rem 0; overflow-x:auto; }}
h2 {{ margin:0 0 .8rem; font-size:1.15rem; }}
table {{ width:100%; border-collapse:collapse; min-width:860px; }}
th, td {{ text-align:left; padding:.55rem .6rem; border-bottom:1px solid var(--line); vertical-align:top; }}
th {{ color:var(--muted); font-weight:600; font-size:.82rem; text-transform:uppercase; letter-spacing:.03em; }}
td.num, th.num {{ text-align:right; font-variant-numeric:tabular-nums; white-space:nowrap; }}
.sub {{ display:block; color:var(--muted); font-size:.78rem; }}
.diff {{ color:#facc15; }}
.bar-row {{ display:grid; grid-template-columns:190px 1fr; gap:.25rem .7rem; margin:.55rem 0; }}
.bar-label {{ grid-row:span 2; align-self:center; font-size:.9rem; }}
.bar-track {{ background:#0b1016; border-radius:5px; height:1.35rem; }}
.bar {{ height:100%; border-radius:5px; display:flex; align-items:center; padding-left:.45rem; font-size:.75rem; white-space:nowrap; min-width:max-content; }}
.bar.go {{ background:linear-gradient(90deg,#0ea5e9,#38bdf8); color:#04121c; }}
.bar.rust {{ background:linear-gradient(90deg,#ea580c,#fb923c); color:#200b00; }}
code {{ background:#0b1016; border:1px solid var(--line); border-radius:4px; padding:.05rem .3rem; }}
.muted {{ color:var(--muted); }}
@media(max-width:700px) {{ .bar-row {{ grid-template-columns:120px 1fr; }} }}
</style>
</head>
<body>
<main>
<h1>Go vs Rust · WML Update 核心操作性能对比</h1>
<p class="lede">同一台局域网主机上运行同功能的 Go 与 Rust 基准程序，覆盖更新引擎的核心操作。每项取 3 次独立进程运行的中位数。</p>
<div class="meta">
<span class="chip">主机 {html.escape(host["hostname"])} · {html.escape(host["machine"])}</span>
<span class="chip">CPU {html.escape(host["cpu_model"])} · {host["cpu_count"]} 核</span>
<span class="chip">内存 {host["mem_total_kb"] / 1024 / 1024:.1f} GiB</span>
<span class="chip">{html.escape(host["platform"])}</span>
<span class="chip">{html.escape(build["go_version"])}</span>
<span class="chip">{html.escape(build["rustc_version"])}</span>
<span class="chip">记录时间 {generated}</span>
</div>

<section>
<h2>汇总</h2>
<table>
<thead><tr>
<th>基准</th><th class="num">Go 中位数 (ms)</th><th class="num">Rust 中位数 (ms)</th>
<th class="num">更快</th><th class="num">Go 吞吐 (MiB/s)</th><th class="num">Rust 吞吐 (MiB/s)</th>
<th class="num">Go 峰值 RSS (MiB)</th><th class="num">Rust 峰值 RSS (MiB)</th>
</tr></thead>
<tbody>
{"".join(table_rows)}
</tbody>
</table>
<p class="muted">峰值 RSS 来自进程峰值统计（Linux <code>/proc/self/status</code> 的 VmHWM，macOS <code>getrusage</code>），包含运行时自身基线（Go 程序内存基线通常高于 Rust）。二进制大小：Go {go_size:,} 字节，Rust {rust_size:,} 字节。</p>
</section>

<section>
<h2>耗时对比</h2>
{"".join(bars)}
</section>

<section>
<h2>基准说明</h2>
<ul>
<li><strong>SHA-256 校验</strong>：64 MiB 确定性数据 × 5 轮。Go 用 <code>crypto/sha256</code>，Rust 用 <code>sha2</code>。</li>
<li><strong>JSON 清单解析</strong>：50 个资源的更新清单 × 20,000 次。Go 用 <code>encoding/json</code>，Rust 用 <code>serde_json</code>，都反序列化到结构体并求和。</li>
<li><strong>NDJSON 事件解析</strong>：200 行 sidecar 事件 × 1,000 轮，逐行反序列化。</li>
<li><strong>文件缓冲拷贝</strong>：64 MiB × 3 次，两边都用 64 KiB 显式缓冲读写，临时目录位于目标主机本地磁盘。</li>
<li><strong>tar.gz 归档解压</strong>：400 个 4 KiB 文件 × 3 次。Go 用 <code>archive/tar</code> + <code>compress/gzip</code>，Rust 用 <code>tar</code> + <code>flate2</code>。</li>
<li><strong>回环 HTTP 更新检查</strong>：每次拉取清单、下载 1 MiB 产物、SHA-256 校验并原子替换目标文件，共 30 次；两边都在本进程内启动 127.0.0.1 HTTP 服务，且不启用连接复用。</li>
<li><strong>并行哈希</strong>：128 MiB 数据分 4 块并发哈希 × 3 轮（该主机 4 核）。</li>
</ul>
<p class="muted">两边均为 release 构建：Go <code>-trimpath</code>（CGO 关闭），Rust <code>--release</code>（LTO、<code>codegen-units=1</code>、strip）。单主机、回环网络、本地磁盘结果，不代表所有平台；原始数据见 <a href="results.json">results.json</a>。</p>
</section>
</main>
</body>
</html>
"""


def render_markdown(payload, rows):
    host = payload["host"]
    build = payload["build"]
    lines = [
        "# Go vs Rust · WML Update 核心操作性能对比",
        "",
        f"- 主机：{host['hostname']} ({host['machine']})",
        f"- CPU：{host['cpu_model']} · {host['cpu_count']} 核",
        f"- 内存：{host['mem_total_kb'] / 1024 / 1024:.1f} GiB",
        f"- 平台：{host['platform']}",
        f"- 构建：{build['go_version']} / {build['rustc_version']}",
        f"- 记录时间：{payload['generated_at']}",
        f"- 二进制大小：Go {build['go_binary_bytes']:,} 字节，Rust {build['rust_binary_bytes']:,} 字节",
        "",
        "每项取 3 次独立进程运行的中位数。",
        "",
        "| 基准 | Go 中位数 (ms) | Rust 中位数 (ms) | 更快 | Go 吞吐 (MiB/s) | Rust 吞吐 (MiB/s) | Go RSS (MiB) | Rust RSS (MiB) |",
        "| --- | ---: | ---: | --- | ---: | ---: | ---: | ---: |",
    ]
    for row in rows:
        title, _ = CASE_META.get(row["case"], (row["case"], ""))
        go_ms, rust_ms = row["go"]["ms"], row["rust"]["ms"]
        faster = "Go" if go_ms < rust_ms else "Rust"
        speedup = max(go_ms, rust_ms) / max(min(go_ms, rust_ms), 1e-9)
        lines.append(
            f"| {title} | {go_ms:.2f} | {rust_ms:.2f} | {faster} ×{speedup:.2f} | "
            f"{row['go']['throughput']:.0f} | {row['rust']['throughput']:.0f} | "
            f"{row['go']['rss_kb'] / 1024:.1f} | {row['rust']['rss_kb'] / 1024:.1f} |"
        )
    lines += [
        "",
        "峰值 RSS 来自进程峰值统计（Linux VmHWM / macOS getrusage），包含运行时基线。",
        "单主机、回环网络、本地磁盘结果，不代表所有平台。",
        "",
    ]
    return "\n".join(lines)


def publish(payload, rows):
    report_html = render_report(payload, rows)
    report_md = render_markdown(payload, rows)
    local_html = ROOT / "report.html"
    local_md = ROOT / "REPORT.md"
    local_html.write_text(report_html, encoding="utf-8")
    local_md.write_text(report_md, encoding="utf-8")

    remote = f"{REMOTE_DIR}"
    scp(local_html, f"{remote}/index.html")
    scp(local_md, f"{remote}/REPORT.md")
    scp(ROOT / "results" / "raw.json", f"{remote}/results.json")

    start = (
        f"cd ~/{remote} && "
        f"(test -f server.pid && kill $(cat server.pid) 2>/dev/null || true); "
        f"nohup python3 -m http.server {PORT} --bind 0.0.0.0 > server.log 2>&1 & "
        f"echo $! > server.pid; sleep 1; cat server.pid"
    )
    pid = ssh(start).strip()
    time.sleep(1)
    url = f"http://{HOST}:{PORT}/"
    try:
        with urllib.request.urlopen(url, timeout=5) as response:
            body = response.read().decode("utf-8", "replace")
        assert "Go vs Rust" in body
        print(f"report served at {url} (pid {pid})")
    except Exception as exc:  # noqa: BLE001
        raise SystemExit(f"report server check failed for {url}: {exc}")


def publish_local(payload, rows):
    report_html = render_report(payload, rows)
    report_md = render_markdown(payload, rows)
    (ROOT / "report-local.html").write_text(report_html, encoding="utf-8")
    (ROOT / "REPORT-local.md").write_text(report_md, encoding="utf-8")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--local", action="store_true", help="run on this machine instead of the LAN host")
    args = parser.parse_args()
    if args.local:
        go_bin, rust_bin = build(local=True)
        meta = local_metadata(go_bin, rust_bin)
        payload = collect_local(go_bin, rust_bin, meta)
        rows = summarize(payload)
        publish_local(payload, rows)
        print(render_markdown(payload, rows))
        return
    need_password()
    go_bin, rust_bin = build()
    meta = local_metadata(go_bin, rust_bin)
    payload = collect(go_bin, rust_bin, meta)
    rows = summarize(payload)
    publish(payload, rows)
    print("\n" + render_markdown(payload, rows))


if __name__ == "__main__":
    main()
