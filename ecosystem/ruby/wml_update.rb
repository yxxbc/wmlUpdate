# frozen_string_literal: true

# Zero-dependency Ruby adapter for the WML Update sidecar.
#
# Wraps `wml-update --json` (NDJSON) and the optional loopback HTTP/SSE API.
# Requires Ruby 3.0+ and uses only the standard library.

require "json"
require "net/http"
require "open3"
require "thread"
require "timeout"
require "uri"

module WmlUpdate
  EXIT_CODES = {
    2 => "config",
    3 => "source",
    4 => "integrity",
    5 => "install",
    6 => "locked",
    130 => "cancelled"
  }.freeze

  class Error < StandardError
    attr_reader :code, :exit_code, :events

    def initialize(code, message, exit_code = nil, events = [])
      super(message)
      @code = code.to_s
      @exit_code = exit_code
      @events = events
    end
  end

  Outcome = Struct.new(:result, :events, :exit_code, :stderr, :argv, keyword_init: true) do
    def status
      result.is_a?(Hash) ? result["status"].to_s : ""
    end
  end

  module_function

  def run(binary:, config: nil, command: "check", current_version: nil, extra: [],
          timeout: nil, cancel: nil, on_event: nil, env: {})
    raise Error.new("cancelled", "cancelled by caller") if cancelled?(cancel)

    argv = [binary.to_s]
    argv.push("--config", config.to_s) unless config.nil?
    argv.push("--json", command.to_s)
    argv.push("--current-version", current_version.to_s) unless current_version.nil?
    argv.concat(extra.map(&:to_s))

    merged_env = ENV.to_h.merge(env.transform_keys(&:to_s).transform_values(&:to_s))
    begin
      stdin_io, stdout_r, stderr_r, wait_thr = Open3.popen3(merged_env, *argv)
    rescue SystemCallError => e
      raise Error.new("config", "cannot start updater: #{e.message}")
    end
    stdin_io.close

    queue = Queue.new
    stdout_thread = Thread.new do
      begin
        stdout_r.each_line { |line| queue << line }
      rescue IOError, Errno::EBADF
        # Stream closed during cancellation.
      ensure
        queue << nil
      end
    end
    stderr_parts = []
    stderr_thread = Thread.new do
      begin
        stderr_r.each_line { |line| stderr_parts << line }
      rescue IOError, Errno::EBADF
        # Stream closed during cancellation.
      end
    end

    events = []
    result = nil
    failure = nil
    deadline = timeout ? monotonic + timeout.to_f : nil

    loop do
      if cancelled?(cancel)
        terminate(wait_thr, stdout_r, stderr_r)
        raise Error.new("cancelled", "cancelled by caller", nil, events)
      end
      wait = 0.1
      if deadline
        remaining = deadline - monotonic
        if remaining <= 0
          terminate(wait_thr, stdout_r, stderr_r)
          raise Error.new("cancelled", "updater timed out after #{timeout}s", nil, events)
        end
        wait = [wait, remaining].min
      end
      begin
        item = Timeout.timeout(wait) { queue.pop }
      rescue Timeout::Error
        next
      end
      break if item.nil?

      line = item.strip
      next if line.empty?

      begin
        obj = JSON.parse(line)
      rescue JSON::ParserError
        next
      end
      next unless obj.is_a?(Hash)

      begin
        on_event&.call(obj)
      rescue StandardError
        # A host callback must not break event draining.
      end

      case obj["type"]
      when "result"
        result = obj["data"] if obj["data"].is_a?(Hash)
        events << obj
      when "error"
        err = obj["error"].is_a?(Hash) ? obj["error"] : {}
        failure = [err["code"]&.to_s || "internal", err["message"]&.to_s || "updater error"]
        events << obj
      when nil, ""
        result = obj
        events << obj
      else
        events << obj
      end
    end

    stdout_thread.join
    exit_status = wait_thr.value
    stderr_thread.join
    code = exit_status.exitstatus
    code ||= 1 if exit_status.termsig
    code ||= 0
    stderr = stderr_parts.join

    if failure || code != 0
      fcode, fmsg = if failure
                      failure
                    else
                      mapped = EXIT_CODES.fetch(code, "internal")
                      message = stderr.strip.empty? ? "updater exited with code #{code}" : stderr.strip
                      [mapped, message]
                    end
      raise Error.new(fcode, fmsg, code, events)
    end

    Outcome.new(result: result, events: events, exit_code: code, stderr: stderr, argv: argv)
  ensure
    [stdout_r, stderr_r].compact.each do |io|
      io.close unless io.closed?
    rescue IOError
      nil
    end
  end

  def cancelled?(cancel)
    cancel && cancel.respond_to?(:set?) && cancel.set?
  end

  def monotonic
    Process.clock_gettime(Process::CLOCK_MONOTONIC)
  end

  def terminate(wait_thr, *ios)
    begin
      Process.kill("KILL", wait_thr.pid)
    rescue StandardError
      nil
    end
    begin
      wait_thr.join(2)
    rescue StandardError
      nil
    end
    ios.compact.each do |io|
      io.close unless io.closed?
    rescue IOError
      nil
    end
  end

  class Server
    attr_reader :base_url, :token, :pid

    def self.start(binary:, config:, env: {}, token: nil, startup_timeout: 15)
      argv = [binary.to_s, "--config", config.to_s, "--json", "serve"]
      merged_env = ENV.to_h.merge(env.transform_keys(&:to_s).transform_values(&:to_s))
      merged_env["WML_UPDATE_TOKEN"] = token if token

      begin
        stdin_io, stdout_r, stderr_r, wait_thr = Open3.popen3(merged_env, *argv)
      rescue SystemCallError => e
        raise Error.new("config", "cannot start updater server: #{e.message}")
      end
      stdin_io.close
      stderr_parts = []
      stderr_thread = Thread.new do
        begin
          stderr_r.each_line { |line| stderr_parts << line }
        rescue IOError, Errno::EBADF
          nil
        end
      end
      queue = Queue.new
      stdout_thread = Thread.new do
        begin
          stdout_r.each_line { |line| queue << line }
        rescue IOError, Errno::EBADF
          nil
        ensure
          queue << nil
        end
      end

      deadline = Process.clock_gettime(Process::CLOCK_MONOTONIC) + startup_timeout
      ready = nil
      while ready.nil?
        remaining = deadline - Process.clock_gettime(Process::CLOCK_MONOTONIC)
        if remaining <= 0
          terminate(wait_thr, stdout_r, stderr_r)
          raise Error.new("internal", "timed out waiting for the serve ready line")
        end
        begin
          item = Timeout.timeout([0.2, remaining].min) { queue.pop }
        rescue Timeout::Error
          if !wait_thr.alive?
            message = stderr_parts.join.strip
            raise Error.new("internal", message.empty? ? "server exited before becoming ready" : message)
          end
          next
        end
        break if item.nil?

        line = item.strip
        next if line.empty?

        begin
          obj = JSON.parse(line)
        rescue JSON::ParserError
          next
        end
        ready = obj if obj.is_a?(Hash) && obj["type"] == "ready"
      end
      if ready.nil?
        message = stderr_parts.join.strip
        raise Error.new("internal", message.empty? ? "server exited before becoming ready" : message)
      end
      ready_token = ready["token"] || token || merged_env["WML_UPDATE_TOKEN"]
      if ready["url"].to_s.empty? || ready_token.to_s.empty?
        terminate(wait_thr, stdout_r, stderr_r)
        raise Error.new("internal", "serve ready line did not include a url or token")
      end

      new(
        base_url: ready["url"].to_s,
        token: ready_token.to_s,
        pid: wait_thr.pid,
        wait_thr: wait_thr,
        stdout_io: stdout_r,
        stderr_io: stderr_r,
        stdout_thread: stdout_thread,
        stderr_thread: stderr_thread,
        stderr_parts: stderr_parts
      )
    end

    def initialize(base_url:, token:, pid:, wait_thr:, stdout_io:, stderr_io:,
                   stdout_thread:, stderr_thread:, stderr_parts:)
      @base_url = base_url.sub(%r{/+\z}, "")
      @token = token
      @pid = pid
      @wait_thr = wait_thr
      @stdout_io = stdout_io
      @stderr_io = stderr_io
      @stdout_thread = stdout_thread
      @stderr_thread = stderr_thread
      @stderr_parts = stderr_parts
      @closed = false
    end

    def request(method, path, payload = nil, timeout: 30, headers: {})
      uri = URI.parse(@base_url + path)
      http = Net::HTTP.new(uri.host, uri.port)
      http.use_ssl = uri.scheme == "https"
      http.open_timeout = timeout
      http.read_timeout = timeout
      request_class = {
        "GET" => Net::HTTP::Get,
        "POST" => Net::HTTP::Post,
        "PUT" => Net::HTTP::Put,
        "DELETE" => Net::HTTP::Delete
      }.fetch(method.to_s.upcase, Net::HTTP::Get)
      req = request_class.new(uri.request_uri)
      req["Authorization"] = "Bearer #{@token}"
      headers.each { |key, value| req[key.to_s] = value.to_s }
      unless payload.nil?
        req["Content-Type"] = "application/json"
        req.body = JSON.generate(payload)
      end
      begin
        response = http.request(req)
      rescue StandardError => e
        raise Error.new("network", "request failed: #{e.message}")
      end
      body = response.body.to_s
      obj = begin
        body.empty? ? {} : JSON.parse(body)
      rescue JSON::ParserError
        { "data" => body }
      end
      obj = { "data" => obj } unless obj.is_a?(Hash)
      code = response.code.to_i
      unless code.between?(200, 299)
        err = obj["error"].is_a?(Hash) ? obj["error"] : {}
        message = err["message"]&.to_s
        message = body.empty? ? "HTTP #{response.code}" : body if message.nil? || message.empty?
        raise Error.new(err["code"]&.to_s || "http", message, code)
      end
      obj
    end

    def health
      request("GET", "/v1/health")
    end

    def info
      request("GET", "/v1/info")
    end

    def status
      request("GET", "/v1/status")
    end

    def check(current_version = nil)
      payload = {}
      payload["current_version"] = current_version unless current_version.nil?
      request("POST", "/v1/check", payload)
    end

    def update(current_version = nil, force: false, defer: false, wait_pids: [])
      payload = { "force" => force, "defer" => defer, "wait_pids" => wait_pids }
      payload["current_version"] = current_version unless current_version.nil?
      request("POST", "/v1/update", payload)
    end

    def fetch(current_version = nil, output: nil)
      payload = {}
      payload["current_version"] = current_version unless current_version.nil?
      payload["output"] = output unless output.nil?
      request("POST", "/v1/fetch", payload)
    end

    def rollback
      request("POST", "/v1/rollback", {})
    end

    def mark(version, sha256: nil)
      payload = { "version" => version }
      payload["sha256"] = sha256 unless sha256.nil?
      request("POST", "/v1/mark", payload)
    end

    def jobs
      obj = request("GET", "/v1/jobs")
      obj["jobs"].is_a?(Array) ? obj["jobs"] : []
    end

    def job(job_id)
      request("GET", "/v1/jobs/#{job_id}")
    end

    def cancel(job_id)
      request("POST", "/v1/jobs/#{job_id}/cancel", {})
    end

    def wait_job(job_id, timeout: 60, poll: 0.05)
      deadline = Process.clock_gettime(Process::CLOCK_MONOTONIC) + timeout.to_f
      loop do
        snapshot = job(job_id)
        return snapshot unless snapshot["status"] == "running"
        if Process.clock_gettime(Process::CLOCK_MONOTONIC) >= deadline
          raise Error.new("cancelled", "timed out waiting for job #{job_id}")
        end
        sleep(poll)
      end
    end

    def events(job_id, last_event_id: nil, timeout: 60)
      uri = URI.parse("#{@base_url}/v1/jobs/#{job_id}/events")
      http = Net::HTTP.new(uri.host, uri.port)
      http.use_ssl = uri.scheme == "https"
      http.read_timeout = timeout
      req = Net::HTTP::Get.new(uri.request_uri)
      req["Authorization"] = "Bearer #{@token}"
      req["Accept"] = "text/event-stream"
      req["Last-Event-ID"] = last_event_id.to_s unless last_event_id.nil?

      emitted = []
      data_lines = []
      buffer = +""
      flush = lambda do
        next if data_lines.empty?

        payload = data_lines.join("\n")
        data_lines = []
        begin
          obj = JSON.parse(payload)
          emitted << obj if obj.is_a?(Hash)
        rescue JSON::ParserError
          nil
        end
      end

      begin
        http.request(req) do |response|
          code = response.code.to_i
          unless code.between?(200, 299)
            body = +""
            response.read_body { |chunk| body << chunk }
            obj = begin
              JSON.parse(body)
            rescue JSON::ParserError
              {}
            end
            err = obj.is_a?(Hash) && obj["error"].is_a?(Hash) ? obj["error"] : {}
            message = err["message"]&.to_s
            message = body.empty? ? "HTTP #{response.code}" : body if message.nil? || message.empty?
            raise Error.new(err["code"]&.to_s || "http", message, code)
          end
          response.read_body do |chunk|
            buffer << chunk
            while (index = buffer.index("\n"))
              line = buffer.slice!(0, index + 1).chomp("\n").chomp("\r")
              if line.empty?
                flush.call
              elsif line.start_with?(":")
                next
              elsif line.start_with?("data:")
                value = line[5..] || ""
                value = value[1..] if value.start_with?(" ")
                data_lines << value
              end
            end
          end
        end
      rescue Error
        raise
      rescue StandardError => e
        raise Error.new("network", "event stream failed: #{e.message}")
      end
      flush.call
      emitted
    end

    def stderr
      @stderr_parts.join
    end

    def close
      return if @closed

      @closed = true
      begin
        Process.kill("TERM", @pid)
      rescue StandardError
        nil
      end
      begin
        @wait_thr.join(5)
      rescue StandardError
        nil
      end
      if @wait_thr.alive?
        begin
          Process.kill("KILL", @pid)
        rescue StandardError
          nil
        end
        begin
          @wait_thr.join(2)
        rescue StandardError
          nil
        end
      end
      [@stdout_io, @stderr_io].compact.each do |io|
        io.close unless io.closed?
      rescue IOError
        nil
      end
      [@stdout_thread, @stderr_thread].compact.each do |thread|
        thread.join(1)
      rescue StandardError
        nil
      end
    end
  end
end
