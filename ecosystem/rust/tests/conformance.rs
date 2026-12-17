use std::env;
use std::fs;
use std::io::{Read, Write};
use std::net::TcpListener;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{SystemTime, UNIX_EPOCH};

use wml_update::{run_update, UpdateError, Value};

const GOOD_SHA: &str = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7";
const ARTIFACT: &[u8] = b"file 2.0.0\n";

fn binary() -> PathBuf {
    env::var_os("WML_UPDATE_BIN")
        .map(PathBuf::from)
        .unwrap_or_else(|| panic!("set WML_UPDATE_BIN to a wml-update binary"))
}

fn os_name() -> &'static str {
    match env::consts::OS {
        "macos" => "darwin",
        "windows" => "windows",
        other => other,
    }
}

fn arch_name() -> &'static str {
    match env::consts::ARCH {
        "aarch64" => "arm64",
        "x86_64" => "amd64",
        other => other,
    }
}

fn json_escape(input: &str) -> String {
    let mut out = String::new();
    for ch in input.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if c < ' ' => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out
}

fn temp_dir(tag: &str) -> PathBuf {
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_nanos();
    let dir = env::temp_dir().join(format!(
        "wml-rust-{tag}-{}-{nanos}",
        std::process::id()
    ));
    fs::create_dir_all(&dir).unwrap();
    dir
}

fn manifest(sha: &str) -> String {
    format!(
        r#"{{"schema_version":1,"app_id":"com.wml.rust.test","channel":"stable","version":"2.0.0","notes":"rust fixture","assets":[{{"name":"app-2.0.0.bin","os":"{}","arch":"{}","url":"app-2.0.0.bin","sha256":"{}","size":{},"format":"raw"}}]}}"#,
        os_name(),
        arch_name(),
        sha,
        ARTIFACT.len()
    )
}

struct MockServer {
    addr: String,
    requests: Arc<Mutex<Vec<String>>>,
}

impl MockServer {
    fn start(sha: &str) -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap().to_string();
        let manifest_body = manifest(sha);
        let requests = Arc::new(Mutex::new(Vec::new()));
        let requests_thread = Arc::clone(&requests);
        thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(mut stream) = stream else { break };
                let mut buf = [0u8; 4096];
                let n = stream.read(&mut buf).unwrap_or(0);
                let request = String::from_utf8_lossy(&buf[..n]);
                let path = request
                    .lines()
                    .next()
                    .and_then(|line| line.split_whitespace().nth(1))
                    .unwrap_or("/")
                    .to_string();
                requests_thread.lock().unwrap().push(path.clone());
                let (status, body, content_type): (&str, Vec<u8>, &str) =
                    if path == "/manifest.json" {
                        ("200 OK", manifest_body.clone().into_bytes(), "application/json")
                    } else if path == "/app-2.0.0.bin" {
                        ("200 OK", ARTIFACT.to_vec(), "application/octet-stream")
                    } else {
                        ("404 Not Found", b"not found".to_vec(), "text/plain")
                    };
                let header = format!(
                    "HTTP/1.1 {status}\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                    body.len()
                );
                let _ = stream.write_all(header.as_bytes());
                let _ = stream.write_all(&body);
                let _ = stream.flush();
            }
        });
        Self { addr, requests }
    }

    fn manifest_url(&self) -> String {
        format!("http://{}/manifest.json", self.addr)
    }

    fn requests(&self) -> Vec<String> {
        self.requests.lock().unwrap().clone()
    }
}

fn write_config(dir: &Path, manifest_url: &str, target: &Path, state: &Path, current: &str) -> PathBuf {
    let config = dir.join("updater.json");
    let body = format!(
        r#"{{
  "schema_version": 1,
  "app_id": "com.wml.rust.test",
  "channel": "stable",
  "current_version": "{}",
  "source": {{"type": "static", "manifest_url": "{}"}},
  "asset_rules": [{{"os": "{}", "arch": "{}", "match": "app-*.bin", "format": "raw"}}],
  "install": {{"type": "file", "path": "{}", "keep_backups": 1}},
  "state_dir": "{}",
  "download": {{"timeout": "20s", "retries": 1, "stall_timeout": "4s"}}
}}"#,
        current,
        json_escape(manifest_url),
        os_name(),
        arch_name(),
        json_escape(&target.to_string_lossy()),
        json_escape(&state.to_string_lossy())
    );
    fs::write(&config, body).unwrap();
    config
}

fn setup(tag: &str, sha: &str) -> (MockServer, PathBuf, PathBuf, PathBuf) {
    let dir = temp_dir(tag);
    let server = MockServer::start(sha);
    let target = dir.join("app.bin");
    let state = dir.join("state");
    fs::write(&target, b"file 1.0.0\n").unwrap();
    let config = write_config(&dir, &server.manifest_url(), &target, &state, "1.0.0");
    (server, config, target, state)
}

#[test]
fn ndjson_check_update_and_recheck() {
    let (server, config, target, _state) = setup("happy", GOOD_SHA);
    let binary = binary();

    let events = Arc::new(Mutex::new(Vec::<Value>::new()));
    let events_ref = Arc::clone(&events);
    let check = wml_update::run_update_with(
        &binary,
        Some(&config),
        "check",
        Some("1.0.0"),
        &[],
        None,
        &[],
        &mut |event| events_ref.lock().unwrap().push(event.clone()),
    )
    .unwrap();
    assert_eq!(check.status(), "update_available");
    assert_eq!(
        check
            .result
            .as_ref()
            .and_then(|value| value.get("latest_version"))
            .and_then(Value::as_str),
        Some("2.0.0")
    );
    assert!(!events.lock().unwrap().is_empty());

    let update = run_update(&binary, Some(&config), "update", Some("1.0.0")).unwrap();
    assert_eq!(update.status(), "updated");
    assert_eq!(fs::read(&target).unwrap(), ARTIFACT);
    assert!(server.requests().iter().any(|path| path == "/app-2.0.0.bin"));

    let again = run_update(&binary, Some(&config), "check", Some("2.0.0")).unwrap();
    assert_eq!(again.status(), "up_to_date");
}

#[test]
fn integrity_error_is_typed() {
    let zeros = "0".repeat(64);
    let (_server, config, target, _state) = setup("integrity", &zeros);
    let binary = binary();
    let error = run_update(&binary, Some(&config), "update", Some("1.0.0")).unwrap_err();
    assert!(matches!(error, UpdateError { .. }));
    assert_eq!(error.code, "integrity");
    assert_eq!(error.exit_code, Some(4));
    assert!(!error.events.is_empty());
    assert_eq!(fs::read(&target).unwrap(), b"file 1.0.0\n");
}
