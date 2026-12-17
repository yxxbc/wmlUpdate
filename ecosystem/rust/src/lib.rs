//! Zero-dependency Rust adapter for the WML Update sidecar NDJSON protocol.
//!
//! The adapter spawns `wml-update --json` with an argv array, parses one JSON
//! object per stdout line, exposes the stable error code and checks the process
//! exit code. Prefer waiting for the terminal `result`/`error` event while
//! draining stdout; use `run_update_with` to observe events and bound runtime.

use std::collections::BTreeMap;
use std::fmt;
use std::io::{BufRead, BufReader};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::mpsc::{self, RecvTimeoutError};
use std::thread;
use std::time::{Duration, Instant};

/// A parsed JSON value from the sidecar protocol.
#[derive(Debug, Clone, PartialEq)]
pub enum Value {
    Null,
    Bool(bool),
    Number(f64),
    String(String),
    Array(Vec<Value>),
    Object(BTreeMap<String, Value>),
}

impl Value {
    pub fn get(&self, key: &str) -> Option<&Value> {
        match self {
            Value::Object(map) => map.get(key),
            _ => None,
        }
    }

    pub fn as_str(&self) -> Option<&str> {
        match self {
            Value::String(value) => Some(value),
            _ => None,
        }
    }

    pub fn as_bool(&self) -> Option<bool> {
        match self {
            Value::Bool(value) => Some(*value),
            _ => None,
        }
    }

    pub fn as_f64(&self) -> Option<f64> {
        match self {
            Value::Number(value) => Some(*value),
            _ => None,
        }
    }
}

struct Parser<'a> {
    src: &'a str,
    bytes: &'a [u8],
    pos: usize,
}

impl<'a> Parser<'a> {
    fn skip_ws(&mut self) {
        while self.pos < self.bytes.len() {
            match self.bytes[self.pos] {
                b' ' | b'\n' | b'\r' | b'\t' => self.pos += 1,
                _ => break,
            }
        }
    }

    fn peek(&self) -> Option<u8> {
        self.bytes.get(self.pos).copied()
    }

    fn value(&mut self) -> Result<Value, String> {
        self.skip_ws();
        match self.peek() {
            Some(b'{') => self.object(),
            Some(b'[') => self.array(),
            Some(b'"') => self.string().map(Value::String),
            Some(b't') => self.literal("true", Value::Bool(true)),
            Some(b'f') => self.literal("false", Value::Bool(false)),
            Some(b'n') => self.literal("null", Value::Null),
            Some(b'-') | Some(b'0'..=b'9') => self.number(),
            Some(other) => Err(format!("unexpected byte {} at {}", other, self.pos)),
            None => Err("unexpected end of JSON".to_string()),
        }
    }

    fn literal(&mut self, word: &str, value: Value) -> Result<Value, String> {
        if self.src[self.pos..].starts_with(word) {
            self.pos += word.len();
            Ok(value)
        } else {
            Err(format!("invalid literal at {}", self.pos))
        }
    }

    fn object(&mut self) -> Result<Value, String> {
        self.pos += 1;
        let mut map = BTreeMap::new();
        self.skip_ws();
        if self.peek() == Some(b'}') {
            self.pos += 1;
            return Ok(Value::Object(map));
        }
        loop {
            self.skip_ws();
            if self.peek() != Some(b'"') {
                return Err(format!("expected object key at {}", self.pos));
            }
            let key = self.string()?;
            self.skip_ws();
            if self.peek() != Some(b':') {
                return Err(format!("expected ':' at {}", self.pos));
            }
            self.pos += 1;
            let value = self.value()?;
            map.insert(key, value);
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b'}') => {
                    self.pos += 1;
                    return Ok(Value::Object(map));
                }
                _ => return Err(format!("expected ',' or '}}' at {}", self.pos)),
            }
        }
    }

    fn array(&mut self) -> Result<Value, String> {
        self.pos += 1;
        let mut items = Vec::new();
        self.skip_ws();
        if self.peek() == Some(b']') {
            self.pos += 1;
            return Ok(Value::Array(items));
        }
        loop {
            items.push(self.value()?);
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b']') => {
                    self.pos += 1;
                    return Ok(Value::Array(items));
                }
                _ => return Err(format!("expected ',' or ']' at {}", self.pos)),
            }
        }
    }

    fn string(&mut self) -> Result<String, String> {
        self.pos += 1;
        let mut out = String::new();
        loop {
            let Some(byte) = self.peek() else {
                return Err("unterminated string".to_string());
            };
            match byte {
                b'"' => {
                    self.pos += 1;
                    return Ok(out);
                }
                b'\\' => {
                    self.pos += 1;
                    let Some(escaped) = self.peek() else {
                        return Err("unterminated escape".to_string());
                    };
                    self.pos += 1;
                    match escaped {
                        b'"' => out.push('"'),
                        b'\\' => out.push('\\'),
                        b'/' => out.push('/'),
                        b'b' => out.push('\u{0008}'),
                        b'f' => out.push('\u{000c}'),
                        b'n' => out.push('\n'),
                        b'r' => out.push('\r'),
                        b't' => out.push('\t'),
                        b'u' => {
                            let unit = self.hex4()?;
                            if (0xD800..=0xDBFF).contains(&unit)
                                && self.src[self.pos..].starts_with("\\u")
                            {
                                self.pos += 2;
                                let low = self.hex4()?;
                                if (0xDC00..=0xDFFF).contains(&low) {
                                    let combined = 0x10000
                                        + (((unit as u32) - 0xD800) << 10)
                                        + ((low as u32) - 0xDC00);
                                    out.push(char::from_u32(combined).unwrap_or('\u{FFFD}'));
                                } else {
                                    out.push('\u{FFFD}');
                                }
                            } else {
                                out.push(char::from_u32(unit as u32).unwrap_or('\u{FFFD}'));
                            }
                        }
                        other => return Err(format!("invalid escape '{}'", other as char)),
                    }
                }
                byte if byte < 0x20 => return Err("control character in string".to_string()),
                byte if byte < 0x80 => {
                    out.push(byte as char);
                    self.pos += 1;
                }
                _ => {
                    let len = if byte & 0xE0 == 0xC0 {
                        2
                    } else if byte & 0xF0 == 0xE0 {
                        3
                    } else {
                        4
                    };
                    let end = self.pos + len;
                    if end > self.bytes.len() {
                        return Err("invalid UTF-8 in string".to_string());
                    }
                    let chunk = &self.src[self.pos..end];
                    out.push_str(chunk);
                    self.pos = end;
                }
            }
        }
    }

    fn hex4(&mut self) -> Result<u16, String> {
        if self.pos + 4 > self.bytes.len() {
            return Err("short unicode escape".to_string());
        }
        let digits = &self.src[self.pos..self.pos + 4];
        let value = u16::from_str_radix(digits, 16)
            .map_err(|_| format!("invalid unicode escape {}", digits))?;
        self.pos += 4;
        Ok(value)
    }

    fn number(&mut self) -> Result<Value, String> {
        let start = self.pos;
        if self.peek() == Some(b'-') {
            self.pos += 1;
        }
        while matches!(self.peek(), Some(b'0'..=b'9')) {
            self.pos += 1;
        }
        if self.peek() == Some(b'.') {
            self.pos += 1;
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        if matches!(self.peek(), Some(b'e') | Some(b'E')) {
            self.pos += 1;
            if matches!(self.peek(), Some(b'+') | Some(b'-')) {
                self.pos += 1;
            }
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        let text = &self.src[start..self.pos];
        text.parse::<f64>()
            .map(Value::Number)
            .map_err(|_| format!("invalid number {}", text))
    }
}

/// Parse one JSON value, such as a line from the sidecar NDJSON stream.
pub fn parse_json(input: &str) -> Result<Value, String> {
    let mut parser = Parser {
        src: input,
        bytes: input.as_bytes(),
        pos: 0,
    };
    let value = parser.value()?;
    parser.skip_ws();
    if parser.pos != parser.bytes.len() {
        return Err(format!("trailing data at byte {}", parser.pos));
    }
    Ok(value)
}

/// A stable updater failure with its machine-readable code.
#[derive(Debug, Clone)]
pub struct UpdateError {
    pub code: String,
    pub message: String,
    pub exit_code: Option<i32>,
    pub events: Vec<Value>,
}

impl UpdateError {
    pub fn new(
        code: impl Into<String>,
        message: impl Into<String>,
        exit_code: Option<i32>,
        events: Vec<Value>,
    ) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            exit_code,
            events,
        }
    }
}

impl fmt::Display for UpdateError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "updater error [{}]: {}", self.code, self.message)
    }
}

impl std::error::Error for UpdateError {}

/// Result of a completed updater command.
#[derive(Debug, Clone)]
pub struct Outcome {
    pub result: Option<Value>,
    pub events: Vec<Value>,
    pub exit_code: i32,
    pub stderr: String,
}

impl Outcome {
    pub fn status(&self) -> &str {
        self.result
            .as_ref()
            .and_then(|value| value.get("status"))
            .and_then(Value::as_str)
            .unwrap_or("")
    }
}

fn exit_code_name(code: i32) -> &'static str {
    match code {
        2 => "config",
        3 => "source",
        4 => "integrity",
        5 => "install",
        6 => "locked",
        130 => "cancelled",
        _ => "internal",
    }
}

/// Run one updater command without a timeout or event callback.
pub fn run_update(
    binary: &Path,
    config: Option<&Path>,
    command: &str,
    current_version: Option<&str>,
) -> Result<Outcome, UpdateError> {
    let mut ignore = |_: &Value| {};
    run_update_with(
        binary,
        config,
        command,
        current_version,
        &[],
        None,
        &[],
        &mut ignore,
    )
}

/// Run one updater command, optionally bounding runtime, overriding environment
/// variables and observing each parsed event.
#[allow(clippy::too_many_arguments)]
pub fn run_update_with(
    binary: &Path,
    config: Option<&Path>,
    command: &str,
    current_version: Option<&str>,
    extra: &[String],
    timeout: Option<Duration>,
    env: &[(&str, &str)],
    on_event: &mut dyn FnMut(&Value),
) -> Result<Outcome, UpdateError> {
    let mut args: Vec<String> = Vec::new();
    if let Some(config) = config {
        args.push("--config".to_string());
        args.push(config.to_string_lossy().into_owned());
    }
    args.push("--json".to_string());
    args.push(command.to_string());
    if let Some(version) = current_version {
        args.push("--current-version".to_string());
        args.push(version.to_string());
    }
    args.extend(extra.iter().cloned());

    let mut child = Command::new(binary)
        .args(&args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .envs(env.iter().copied())
        .spawn()
        .map_err(|err| {
            UpdateError::new(
                "config",
                format!("cannot start updater: {err}"),
                None,
                Vec::new(),
            )
        })?;
    let stdout = child.stdout.take().ok_or_else(|| {
        UpdateError::new("internal", "updater stdout was not captured", None, Vec::new())
    })?;
    let stderr = child.stderr.take().ok_or_else(|| {
        UpdateError::new("internal", "updater stderr was not captured", None, Vec::new())
    })?;

    let (tx, rx) = mpsc::channel::<Option<String>>();
    let stdout_thread = thread::spawn(move || {
        let reader = BufReader::new(stdout);
        for line in reader.lines() {
            match line {
                Ok(line) => {
                    if tx.send(Some(line)).is_err() {
                        break;
                    }
                }
                Err(_) => break,
            }
        }
        let _ = tx.send(None);
    });
    let stderr_thread = thread::spawn(move || {
        let mut collected = String::new();
        let reader = BufReader::new(stderr);
        for line in reader.lines() {
            if let Ok(line) = line {
                collected.push_str(&line);
                collected.push('\n');
            }
        }
        collected
    });

    let deadline = timeout.map(|duration| Instant::now() + duration);
    let mut events: Vec<Value> = Vec::new();
    let mut result: Option<Value> = None;
    let mut failure: Option<(String, String)> = None;
    let mut timed_out = false;

    loop {
        let received = match deadline {
            Some(deadline) => {
                let now = Instant::now();
                if now >= deadline {
                    timed_out = true;
                    break;
                }
                match rx.recv_timeout(deadline - now) {
                    Ok(value) => value,
                    Err(RecvTimeoutError::Timeout) => {
                        timed_out = true;
                        break;
                    }
                    Err(RecvTimeoutError::Disconnected) => break,
                }
            }
            None => match rx.recv() {
                Ok(value) => value,
                Err(_) => break,
            },
        };
        let Some(line) = received else { break };
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let Ok(value) = parse_json(trimmed) else {
            continue;
        };
        on_event(&value);
        match value.get("type").and_then(Value::as_str) {
            Some("result") => {
                if let Some(data) = value.get("data") {
                    if matches!(data, Value::Object(_)) {
                        result = Some(data.clone());
                    }
                }
                events.push(value);
            }
            Some("error") => {
                let error = value.get("error");
                let code = error
                    .and_then(|e| e.get("code"))
                    .and_then(Value::as_str)
                    .unwrap_or("internal")
                    .to_string();
                let message = error
                    .and_then(|e| e.get("message"))
                    .and_then(Value::as_str)
                    .unwrap_or("updater error")
                    .to_string();
                failure = Some((code, message));
                events.push(value);
            }
            Some(_) => events.push(value),
            None => {
                result = Some(value.clone());
                events.push(value);
            }
        }
    }

    if timed_out {
        let _ = child.kill();
        let _ = child.wait();
        let _ = stdout_thread.join();
        let _ = stderr_thread.join();
        return Err(UpdateError::new(
            "cancelled",
            format!(
                "updater timed out after {}ms",
                timeout.unwrap_or_default().as_millis()
            ),
            None,
            events,
        ));
    }

    let status = child.wait().map_err(|err| {
        UpdateError::new(
            "internal",
            format!("wait for updater: {err}"),
            None,
            events.clone(),
        )
    })?;
    let _ = stdout_thread.join();
    let stderr_text = stderr_thread.join().unwrap_or_default();
    let exit_code = status.code().unwrap_or(1);

    if failure.is_some() || exit_code != 0 {
        let (code, message) = match failure {
            Some((code, message)) => (code, message),
            None => (
                exit_code_name(exit_code).to_string(),
                if stderr_text.trim().is_empty() {
                    format!("updater exited with code {exit_code}")
                } else {
                    stderr_text.trim().to_string()
                },
            ),
        };
        return Err(UpdateError::new(code, message, Some(exit_code), events));
    }

    Ok(Outcome {
        result,
        events,
        exit_code,
        stderr: stderr_text,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_nested_events_and_escapes() {
        let value = parse_json(
            r#"{"type":"result","data":{"status":"updated","n":42,"ok":true,"note":"line\n\"quoted\"\u4e2d"}}"#,
        )
        .unwrap();
        assert_eq!(value.get("type").and_then(Value::as_str), Some("result"));
        let data = value.get("data").unwrap();
        assert_eq!(data.get("status").and_then(Value::as_str), Some("updated"));
        assert_eq!(data.get("n").and_then(Value::as_f64), Some(42.0));
        assert_eq!(data.get("ok").and_then(Value::as_bool), Some(true));
        assert_eq!(
            data.get("note").and_then(Value::as_str),
            Some("line\n\"quoted\"中")
        );
    }

    #[test]
    fn rejects_trailing_data() {
        assert!(parse_json("{\"a\":1} trailing").is_err());
        assert!(parse_json("{\"a\":}").is_err());
    }
}
