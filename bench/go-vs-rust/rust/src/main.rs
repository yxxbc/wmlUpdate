use flate2::read::GzDecoder;
use flate2::write::GzEncoder;
use flate2::Compression;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::fs::{self, File};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::time::Instant;

const HASH_SIZE: usize = 64 << 20;
const HASH_ROUNDS: usize = 5;
const COPY_SIZE: usize = 64 << 20;
const COPY_ROUNDS: usize = 3;
const PARALLEL_SIZE: usize = 128 << 20;
const PARALLEL_ROUNDS: usize = 3;
const HTTP_ROUNDS: usize = 30;
const HTTP_ART_SIZE: usize = 1 << 20;

#[derive(Serialize)]
struct Result {
    case: &'static str,
    iterations: usize,
    bytes: u64,
    elapsed_ms: f64,
    ops_per_sec: f64,
    throughput_mb_s: f64,
    peak_rss_kb: i64,
}

#[derive(Serialize, Deserialize)]
struct Manifest {
    schema_version: u32,
    app_id: String,
    channel: String,
    version: String,
    notes: String,
    assets: Vec<Asset>,
}

#[derive(Serialize, Deserialize)]
struct Asset {
    name: String,
    os: String,
    arch: String,
    url: String,
    sha256: String,
    size: usize,
    format: String,
}

#[derive(Serialize, Deserialize)]
struct EventData {
    status: String,
    current_version: String,
    latest_version: String,
    percent: i64,
    message: String,
}

#[derive(Serialize, Deserialize)]
struct Event {
    #[serde(rename = "type")]
    kind: String,
    seq: i64,
    time: String,
    data: EventData,
}

fn fill_deterministic(buf: &mut [u8]) {
    let mut x: u64 = 0x9E37_79B9_7F4A_7C15;
    for b in buf.iter_mut() {
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        *b = x as u8;
    }
}

fn peak_rss_kb() -> i64 {
    if let Ok(data) = fs::read_to_string("/proc/self/status") {
        for line in data.lines() {
            if let Some(rest) = line.strip_prefix("VmHWM:") {
                let fields: Vec<&str> = rest.split_whitespace().collect();
                if let Some(value) = fields.first() {
                    return value.parse().unwrap_or(0);
                }
            }
        }
    }
    unsafe {
        let mut usage: libc::rusage = std::mem::zeroed();
        if libc::getrusage(libc::RUSAGE_SELF, &mut usage) == 0 {
            #[cfg(target_os = "macos")]
            {
                return (usage.ru_maxrss / 1024) as i64;
            }
            #[cfg(not(target_os = "macos"))]
            {
                return usage.ru_maxrss as i64;
            }
        }
    }
    0
}

fn manifest_json() -> String {
    let mut assets = Vec::with_capacity(50);
    for i in 0..50usize {
        let digit = ((i * 37 + 11) % 256) as u8;
        let hex = format!("{digit:02x}").repeat(32);
        assets.push(Asset {
            name: format!("app-2.0.0-{i}.bin"),
            os: "linux".to_string(),
            arch: "amd64".to_string(),
            url: format!("app-2.0.0-{i}.bin"),
            sha256: hex,
            size: 1048576 + i,
            format: "raw".to_string(),
        });
    }
    let manifest = Manifest {
        schema_version: 1,
        app_id: "com.wml.bench".to_string(),
        channel: "stable".to_string(),
        version: "2.0.0".to_string(),
        notes: "benchmark fixture".to_string(),
        assets,
    };
    serde_json::to_string(&manifest).unwrap()
}

fn ndjson_doc() -> String {
    let mut out = String::new();
    for i in 0..200 {
        let event = Event {
            kind: "progress".to_string(),
            seq: i,
            time: format!("2026-12-17T12:00:{:02}Z", i % 60),
            data: EventData {
                status: "downloading".to_string(),
                current_version: "1.0.0".to_string(),
                latest_version: "2.0.0".to_string(),
                percent: i % 100,
                message: "downloading artifact chunk".to_string(),
            },
        };
        out.push_str(&serde_json::to_string(&event).unwrap());
        out.push('\n');
    }
    out
}

fn finish(name: &'static str, iterations: usize, bytes: u64, elapsed_ms: f64) -> Result {
    let secs = elapsed_ms / 1000.0;
    Result {
        case: name,
        iterations,
        bytes,
        elapsed_ms,
        ops_per_sec: iterations as f64 / secs,
        throughput_mb_s: (bytes as f64 / (1024.0 * 1024.0)) / secs,
        peak_rss_kb: peak_rss_kb(),
    }
}

fn bench_sha256() -> Result {
    let mut buf = vec![0u8; HASH_SIZE];
    fill_deterministic(&mut buf);
    let start = Instant::now();
    let mut last = [0u8; 32];
    for i in 0..HASH_ROUNDS {
        buf[0] = i as u8;
        let mut hasher = Sha256::new();
        hasher.update(&buf);
        last = hasher.finalize().into();
    }
    let elapsed = start.elapsed();
    if last[0] == 255 {
        eprintln!("unlikely");
    }
    finish(
        "sha256",
        HASH_ROUNDS,
        (HASH_SIZE * HASH_ROUNDS) as u64,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn bench_json() -> Result {
    let doc = manifest_json();
    const ROUNDS: usize = 20000;
    let start = Instant::now();
    let mut acc: i64 = 0;
    for _ in 0..ROUNDS {
        let m: Manifest = serde_json::from_str(&doc).unwrap();
        for a in &m.assets {
            acc += a.size as i64;
        }
        std::hint::black_box(m.version.len());
    }
    let elapsed = start.elapsed();
    if acc == -1 {
        eprintln!("unlikely");
    }
    finish(
        "json_parse",
        ROUNDS,
        (doc.len() * ROUNDS) as u64,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn bench_ndjson() -> Result {
    let doc = ndjson_doc();
    let lines: Vec<&str> = doc.trim_end_matches('\n').split('\n').collect();
    const ROUNDS: usize = 1000;
    let start = Instant::now();
    let mut acc: i64 = 0;
    for _ in 0..ROUNDS {
        for line in &lines {
            let e: Event = serde_json::from_str(line).unwrap();
            acc += e.seq;
        }
    }
    let elapsed = start.elapsed();
    if acc == -1 {
        eprintln!("unlikely");
    }
    finish(
        "ndjson_parse",
        ROUNDS,
        (doc.len() * ROUNDS) as u64,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn temp_dir(tag: &str) -> PathBuf {
    let mut dir = std::env::temp_dir();
    dir.push(format!("wmlbench-rust-{tag}-{}", std::process::id()));
    fs::create_dir_all(&dir).unwrap();
    dir
}

fn bench_file_copy() -> Result {
    let dir = temp_dir("copy");
    let src = dir.join("src.bin");
    let dst = dir.join("dst.bin");
    let mut chunk = vec![0u8; 64 << 10];
    fill_deterministic(&mut chunk);
    {
        let mut f = File::create(&src).unwrap();
        let mut remaining = COPY_SIZE;
        while remaining > 0 {
            let n = chunk.len().min(remaining);
            f.write_all(&chunk[..n]).unwrap();
            remaining -= n;
        }
    }
    let mut buf = vec![0u8; 64 << 10];
    let start = Instant::now();
    let mut total: u64 = 0;
    for _ in 0..COPY_ROUNDS {
        let mut input = File::open(&src).unwrap();
        let mut output = File::create(&dst).unwrap();
        loop {
            let n = input.read(&mut buf).unwrap();
            if n == 0 {
                break;
            }
            output.write_all(&buf[..n]).unwrap();
            total += n as u64;
        }
    }
    let elapsed = start.elapsed();
    let _ = fs::remove_dir_all(&dir);
    finish(
        "file_copy",
        COPY_ROUNDS,
        total,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn build_tgz(path: &Path) -> u64 {
    let f = File::create(path).unwrap();
    let gz = GzEncoder::new(f, Compression::default());
    let mut builder = tar::Builder::new(gz);
    let content = b"wml update archive fixture line\n".repeat(128);
    let mut total: u64 = 0;
    for i in 0..400usize {
        let name = format!("dir-{:02}/file-{:03}.txt", i % 20, i);
        let mut header = tar::Header::new_gnu();
        header.set_size(content.len() as u64);
        header.set_mode(0o644);
        header.set_mtime(1_700_000_000);
        header.set_cksum();
        builder.append_data(&mut header, &name, content.as_slice()).unwrap();
        total += content.len() as u64;
    }
    let gz = builder.into_inner().unwrap();
    gz.finish().unwrap();
    total
}

fn extract_tgz(path: &Path, dst: &Path) -> u64 {
    let f = File::open(path).unwrap();
    let gz = GzDecoder::new(f);
    let mut archive = tar::Archive::new(gz);
    let mut total: u64 = 0;
    for entry in archive.entries().unwrap() {
        let mut entry = entry.unwrap();
        let entry_type = entry.header().entry_type();
        if entry_type.is_dir() {
            let target = dst.join(entry.path().unwrap());
            fs::create_dir_all(&target).unwrap();
            continue;
        }
        let target = dst.join(entry.path().unwrap());
        if let Some(parent) = target.parent() {
            fs::create_dir_all(parent).unwrap();
        }
        let mut out = File::create(&target).unwrap();
        let n = std::io::copy(&mut entry, &mut out).unwrap();
        total += n;
    }
    total
}

fn bench_archive() -> Result {
    let dir = temp_dir("archive");
    let fixture = dir.join("fixture.tar.gz");
    let _fixture_bytes = build_tgz(&fixture);
    const ROUNDS: usize = 3;
    let start = Instant::now();
    let mut total: u64 = 0;
    for i in 0..ROUNDS {
        let out = dir.join(format!("out-{i}"));
        fs::create_dir_all(&out).unwrap();
        total += extract_tgz(&fixture, &out);
    }
    let elapsed = start.elapsed();
    let _ = fs::remove_dir_all(&dir);
    finish(
        "archive_extract",
        ROUNDS,
        total,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn http_response(body: &[u8], content_type: &str) -> Vec<u8> {
    let header = format!(
        "HTTP/1.1 200 OK\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
        body.len()
    );
    let mut out = Vec::with_capacity(header.len() + body.len());
    out.extend_from_slice(header.as_bytes());
    out.extend_from_slice(body);
    out
}

fn read_request_path(stream: &mut TcpStream) -> Option<String> {
    let mut reader = BufReader::new(stream.try_clone().ok()?);
    let mut request_line = String::new();
    reader.read_line(&mut request_line).ok()?;
    let mut line = String::new();
    loop {
        line.clear();
        if reader.read_line(&mut line).ok()? == 0 || line == "\r\n" || line == "\n" {
            break;
        }
    }
    request_line.split_whitespace().nth(1).map(str::to_string)
}

fn serve_http(listener: TcpListener, manifest: Vec<u8>, artifact: Vec<u8>) {
    for stream in listener.incoming() {
        let Ok(mut stream) = stream else { break };
        let Some(path) = read_request_path(&mut stream) else { continue };
        let response = match path.as_str() {
            "/manifest.json" => http_response(&manifest, "application/json"),
            "/app.bin" => http_response(&artifact, "application/octet-stream"),
            _ => b"HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".to_vec(),
        };
        let _ = stream.write_all(&response);
        let _ = stream.flush();
    }
}

fn http_get(addr: &str, path: &str) -> Vec<u8> {
    let mut stream = TcpStream::connect(addr).unwrap();
    let request = format!("GET {path} HTTP/1.1\r\nHost: {addr}\r\nConnection: close\r\n\r\n");
    stream.write_all(request.as_bytes()).unwrap();
    let mut raw = Vec::new();
    stream.read_to_end(&mut raw).unwrap();
    let split = raw
        .windows(4)
        .position(|w| w == b"\r\n\r\n")
        .expect("no header terminator");
    let headers = String::from_utf8_lossy(&raw[..split]);
    assert!(headers.starts_with("HTTP/1.1 200"));
    let body = &raw[split + 4..];
    if let Some(content_length) = headers
        .lines()
        .find_map(|l| l.strip_prefix("Content-Length:"))
        .and_then(|v| v.trim().parse::<usize>().ok())
    {
        assert_eq!(content_length, body.len());
    }
    body.to_vec()
}

fn bench_http() -> Result {
    let mut artifact = vec![0u8; HTTP_ART_SIZE];
    fill_deterministic(&mut artifact);
    let digest = Sha256::digest(&artifact);
    let manifest = format!(
        r#"{{"schema_version":1,"app_id":"com.wml.bench","channel":"stable","version":"2.0.0","notes":"benchmark fixture","assets":[{{"name":"app.bin","os":"linux","arch":"amd64","url":"/app.bin","sha256":"{}","size":{},"format":"raw"}}]}}"#,
        hex(&digest),
        artifact.len()
    )
    .into_bytes();
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let addr = listener.local_addr().unwrap().to_string();
    let manifest_for_server = manifest.clone();
    let artifact_for_server = artifact.clone();
    std::thread::spawn(move || serve_http(listener, manifest_for_server, artifact_for_server));

    let dir = temp_dir("http");
    let target = dir.join("app.bin");
    let mut total_bytes: u64 = 0;
    let start = Instant::now();
    for _ in 0..HTTP_ROUNDS {
        let doc = http_get(&addr, "/manifest.json");
        total_bytes += doc.len() as u64;
        let m: Manifest = serde_json::from_slice(&doc).unwrap();
        let a = &m.assets[0];
        let payload = http_get(&addr, &a.url);
        total_bytes += payload.len() as u64;
        let digest = Sha256::digest(&payload);
        assert_eq!(hex(&digest), a.sha256);
        let tmp = target.with_extension("bin.tmp");
        fs::write(&tmp, &payload).unwrap();
        fs::rename(&tmp, &target).unwrap();
    }
    let elapsed = start.elapsed();
    let _ = fs::remove_dir_all(&dir);
    finish(
        "http_check",
        HTTP_ROUNDS,
        total_bytes,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn hex(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        out.push_str(&format!("{b:02x}"));
    }
    out
}

fn bench_parallel_hash() -> Result {
    let mut buf = vec![0u8; PARALLEL_SIZE];
    fill_deterministic(&mut buf);
    let workers = 4;
    let chunk = PARALLEL_SIZE / workers;
    let start = Instant::now();
    std::thread::scope(|scope| {
        for part in buf.chunks_mut(chunk) {
            scope.spawn(move || {
                for i in 0..PARALLEL_ROUNDS {
                    part[0] = i as u8;
                    let digest = Sha256::digest(&*part);
                    if digest[0] == 255 {
                        eprintln!("unlikely");
                    }
                }
            });
        }
    });
    let elapsed = start.elapsed();
    finish(
        "parallel_hash",
        PARALLEL_ROUNDS,
        (PARALLEL_SIZE * PARALLEL_ROUNDS) as u64,
        elapsed.as_secs_f64() * 1000.0,
    )
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.len() < 2 {
        eprintln!("usage: wml-bench-rust <case>");
        std::process::exit(2);
    }
    let res = match args[1].as_str() {
        "sha256" => bench_sha256(),
        "json_parse" => bench_json(),
        "ndjson_parse" => bench_ndjson(),
        "file_copy" => bench_file_copy(),
        "archive_extract" => bench_archive(),
        "http_check" => bench_http(),
        "parallel_hash" => bench_parallel_hash(),
        other => {
            eprintln!("unknown case {other}");
            std::process::exit(2);
        }
    };
    println!("{}", serde_json::to_string(&res).unwrap());
}
