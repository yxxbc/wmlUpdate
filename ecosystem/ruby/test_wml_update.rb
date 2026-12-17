#!/usr/bin/env ruby
# frozen_string_literal: true

require "fileutils"
require "json"
require "rbconfig"
require "socket"
require "tmpdir"

$LOAD_PATH.unshift(File.expand_path(__dir__))
require "wml_update"

BINARY = ENV["WML_UPDATE_BIN"]
abort "set WML_UPDATE_BIN to a wml-update binary" if BINARY.nil? || BINARY.empty?

ARTIFACT = "file 2.0.0\n"
GOOD_SHA = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7"
ZERO_SHA = "0" * 64

def assert(condition, message)
  raise message unless condition
end

def platform_names
  os = case RbConfig::CONFIG["host_os"]
       when /darwin/i then "darwin"
       when /mswin|mingw|cygwin/i then "windows"
       else "linux"
       end
  arch = case RbConfig::CONFIG["host_cpu"]
         when /arm64|aarch64/i then "arm64"
         else "amd64"
         end
  [os, arch]
end

def manifest(sha)
  os, arch = platform_names
  JSON.generate(
    schema_version: 1,
    app_id: "com.wml.ruby.test",
    channel: "stable",
    version: "2.0.0",
    notes: "ruby fixture",
    assets: [{
      name: "app-2.0.0.bin",
      os: os,
      arch: arch,
      url: "app-2.0.0.bin",
      sha256: sha,
      size: ARTIFACT.bytesize,
      format: "raw"
    }]
  )
end

class MockFeed
  attr_reader :manifest_url

  def initialize(sha)
    @server = TCPServer.new("127.0.0.1", 0)
    port = @server.addr[1]
    @manifest_url = "http://127.0.0.1:#{port}/manifest.json"
    @manifest = manifest(sha)
    @requests = []
    @mutex = Mutex.new
    @thread = Thread.new do
      loop do
        begin
          client = @server.accept
        rescue IOError, Errno::EBADF
          break
        end
        begin
          request_line = client.gets.to_s
          while (line = client.gets) && line != "\r\n"
            # drain headers
          end
          path = request_line.split[1].to_s
          @mutex.synchronize { @requests << path }
          status, body, content_type =
            case path
            when "/manifest.json" then ["200 OK", @manifest, "application/json"]
            when "/app-2.0.0.bin" then ["200 OK", ARTIFACT, "application/octet-stream"]
            else ["404 Not Found", "not found", "text/plain"]
            end
          client.write(
            "HTTP/1.1 #{status}\r\nContent-Type: #{content_type}\r\n" \
            "Content-Length: #{body.bytesize}\r\nConnection: close\r\n\r\n#{body}"
          )
        rescue StandardError
          nil
        ensure
          client.close rescue nil
        end
      end
    end
  end

  def requests
    @mutex.synchronize { @requests.dup }
  end

  def close
    @server.close rescue nil
    @thread.kill
  end
end

def setup_fixture(tag, sha)
  dir = Dir.mktmpdir("wml-ruby-#{tag}-")
  feed = MockFeed.new(sha)
  target = File.join(dir, "app.bin")
  state = File.join(dir, "state")
  File.write(target, "file 1.0.0\n")
  os, arch = platform_names
  config = File.join(dir, "updater.json")
  File.write(config, JSON.generate(
    schema_version: 1,
    app_id: "com.wml.ruby.test",
    channel: "stable",
    current_version: "1.0.0",
    source: { type: "static", manifest_url: feed.manifest_url },
    asset_rules: [{ os: os, arch: arch, match: "app-*.bin", format: "raw" }],
    install: { type: "file", path: target, keep_backups: 1 },
    state_dir: state,
    download: { timeout: "20s", retries: 1, stall_timeout: "4s" }
  ))
  [dir, feed, config, target]
end

def with_fixture(tag, sha)
  dir, feed, config, target = setup_fixture(tag, sha)
  yield(config, target, feed)
ensure
  feed&.close
  FileUtils.remove_entry(dir) if dir && Dir.exist?(dir)
end

def test_ndjson_check_update_recheck
  with_fixture("happy", GOOD_SHA) do |config, target, feed|
    seen = []
    check = WmlUpdate.run(
      binary: BINARY,
      config: config,
      command: "check",
      current_version: "1.0.0",
      on_event: ->(event) { seen << event }
    )
    assert(check.status == "update_available", "check status=#{check.status}")
    assert(check.result["latest_version"] == "2.0.0", "latest version mismatch")
    assert(seen.any? { |event| event["type"] == "result" }, "missing result event")

    update = WmlUpdate.run(binary: BINARY, config: config, command: "update", current_version: "1.0.0")
    assert(update.status == "updated", "update status=#{update.status}")
    assert(File.read(target) == ARTIFACT, "installed content mismatch")
    assert(feed.requests.include?("/app-2.0.0.bin"), "artifact was not downloaded")

    again = WmlUpdate.run(binary: BINARY, config: config, command: "check", current_version: "2.0.0")
    assert(again.status == "up_to_date", "recheck status=#{again.status}")
  end
end

def test_integrity_error_is_typed
  with_fixture("integrity", ZERO_SHA) do |config, target|
    error = begin
      WmlUpdate.run(binary: BINARY, config: config, command: "update", current_version: "1.0.0")
      nil
    rescue WmlUpdate::Error => e
      e
    end
    assert(error, "expected WmlUpdate::Error")
    assert(error.code == "integrity", "code=#{error.code}")
    assert(error.exit_code == 4, "exit_code=#{error.exit_code}")
    assert(File.read(target) == "file 1.0.0\n", "target changed after integrity error")
  end
end

def test_pre_cancelled_run_does_not_spawn
  cancel = Object.new
  def cancel.set?
    true
  end
  error = begin
    WmlUpdate.run(binary: File.join(Dir.tmpdir, "missing"), config: "missing.json", cancel: cancel)
    nil
  rescue WmlUpdate::Error => e
    e
  end
  assert(error && error.code == "cancelled", "expected cancelled, got #{error&.code}")
end

def test_http_api_jobs_sse_and_rollback
  with_fixture("http", GOOD_SHA) do |config, target|
    server = WmlUpdate::Server.start(binary: BINARY, config: config)
    begin
      assert(server.health["ok"] == true, "health failed")
      assert(server.info["source"] == "static", "info source mismatch")
      checked = server.check("1.0.0")
      assert(checked["status"] == "update_available", "check status=#{checked["status"]}")

      job = server.update("1.0.0")
      assert(job["kind"] == "update", "unexpected job kind")
      events = server.events(job["id"])
      assert(events.any? { |event| event["type"] == "result" }, "SSE missing result")
      snapshot = server.wait_job(job["id"])
      assert(snapshot["status"] == "succeeded", "job status=#{snapshot["status"]}")
      assert(snapshot.dig("result", "status") == "updated", "job result mismatch")
      assert(File.read(target) == ARTIFACT, "installed content mismatch")

      rollback = server.rollback
      rolled = server.wait_job(rollback["id"])
      assert(rolled["status"] == "succeeded", "rollback status=#{rolled["status"]}")
      assert(rolled.dig("result", "status") == "rolled_back", "rollback result mismatch")
      assert(File.read(target) == "file 1.0.0\n", "rollback content mismatch")
      assert(server.status["installed_version"] == "1.0.0", "state version mismatch")
    ensure
      server.close
    end
  end
end

def test_env_token_fallback_and_closed_server_network_error
  with_fixture("token", GOOD_SHA) do |config|
    token = "0123456789abcdef"
    server = WmlUpdate::Server.start(binary: BINARY, config: config, env: { "WML_UPDATE_TOKEN" => token })
    begin
      assert(server.token == token, "token fallback mismatch")
      assert(server.health["ok"] == true, "health failed")
    ensure
      server.close
    end
    error = begin
      server.health
      nil
    rescue WmlUpdate::Error => e
      e
    end
    assert(error && error.code == "network", "expected network error, got #{error&.code}")
  end
end

if __FILE__ == $PROGRAM_NAME
  test_ndjson_check_update_recheck
  test_integrity_error_is_typed
  test_pre_cancelled_run_does_not_spawn
  test_http_api_jobs_sse_and_rollback
  test_env_token_fallback_and_closed_server_network_error
  puts "ruby adapter tests: 5 passed"
end
