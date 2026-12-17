import Foundation

#if canImport(Darwin)
import Darwin
#else
import Glibc
#endif

/// A stable updater failure with its machine-readable code.
public struct WmlUpdateError: Error, CustomStringConvertible {
    public let code: String
    public let message: String
    public let exitCode: Int32?
    public let events: [[String: Any]]

    public var description: String { "updater error [\(code)]: \(message)" }
}

/// Result of a completed updater command.
public struct Outcome {
    public let result: [String: Any]?
    public let events: [[String: Any]]
    public let exitCode: Int32
    public let stderr: String

    public var status: String {
        result?["status"] as? String ?? ""
    }
}

/// Zero-dependency Swift adapter for the WML Update sidecar NDJSON protocol.
public enum WmlUpdate {
    public static func run(
        binary: String,
        config: String? = nil,
        command: String = "check",
        currentVersion: String? = nil
    ) throws -> Outcome {
        try run(
            binary: binary,
            config: config,
            command: command,
            currentVersion: currentVersion,
            extra: [],
            timeout: nil,
            env: [:],
            onEvent: nil
        )
    }

    public static func run(
        binary: String,
        config: String?,
        command: String,
        currentVersion: String?,
        extra: [String] = [],
        timeout: TimeInterval? = nil,
        env: [String: String] = [:],
        onEvent: (([String: Any]) -> Void)? = nil
    ) throws -> Outcome {
        var arguments: [String] = []
        if let config = config {
            arguments.append(contentsOf: ["--config", config])
        }
        arguments.append(contentsOf: ["--json", command])
        if let version = currentVersion {
            arguments.append(contentsOf: ["--current-version", version])
        }
        arguments.append(contentsOf: extra)

        let process = Process()
        process.executableURL = URL(fileURLWithPath: binary)
        process.arguments = arguments
        var environment = ProcessInfo.processInfo.environment
        for (key, value) in env {
            environment[key] = value
        }
        process.environment = environment
        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        process.standardOutput = stdoutPipe
        process.standardError = stderrPipe
        process.standardInput = FileHandle.nullDevice
        do {
            try process.run()
        } catch {
            throw WmlUpdateError(
                code: "config",
                message: "cannot start updater: \(error.localizedDescription)",
                exitCode: nil,
                events: []
            )
        }

        let lock = NSLock()
        var events: [[String: Any]] = []
        var result: [String: Any]?
        var failure: (code: String, message: String)?
        var stderrText = ""
        let group = DispatchGroup()

        group.enter()
        Thread.detachNewThread {
            var buffer = Data()
            let handle = stdoutPipe.fileHandleForReading
            while true {
                let data = handle.availableData
                if data.isEmpty { break }
                buffer.append(data)
                while let newline = buffer.firstIndex(of: 10) {
                    let lineData = buffer.subdata(in: buffer.startIndex..<newline)
                    buffer.removeSubrange(buffer.startIndex...newline)
                    guard
                        let line = String(data: lineData, encoding: .utf8)?
                            .trimmingCharacters(in: .whitespacesAndNewlines),
                        !line.isEmpty,
                        let parsed = try? JSONSerialization.jsonObject(with: Data(line.utf8)),
                        let obj = parsed as? [String: Any]
                    else { continue }
                    onEvent?(obj)
                    lock.lock()
                    if let type = obj["type"] as? String {
                        if type == "result" {
                            if let data = obj["data"] as? [String: Any] {
                                result = data
                            }
                            events.append(obj)
                        } else if type == "error" {
                            let err = obj["error"] as? [String: Any] ?? [:]
                            failure = (
                                err["code"] as? String ?? "internal",
                                err["message"] as? String ?? "updater error"
                            )
                            events.append(obj)
                        } else {
                            events.append(obj)
                        }
                    } else {
                        result = obj
                        events.append(obj)
                    }
                    lock.unlock()
                }
            }
            group.leave()
        }

        group.enter()
        Thread.detachNewThread {
            let data = stderrPipe.fileHandleForReading.readDataToEndOfFile()
            lock.lock()
            stderrText = String(data: data, encoding: .utf8) ?? ""
            lock.unlock()
            group.leave()
        }

        var timedOut = false
        if let timeout = timeout {
            let deadline = Date().addingTimeInterval(timeout)
            while process.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.01)
            }
            if process.isRunning {
                timedOut = true
                process.terminate()
                Thread.sleep(forTimeInterval: 0.1)
                if process.isRunning {
                    kill(process.processIdentifier, SIGKILL)
                }
            }
        }
        process.waitUntilExit()
        group.wait()

        lock.lock()
        let finalEvents = events
        let finalResult = result
        let finalFailure = failure
        let finalStderr = stderrText
        lock.unlock()

        if timedOut {
            throw WmlUpdateError(
                code: "cancelled",
                message: "updater timed out after \(timeout ?? 0)s",
                exitCode: nil,
                events: finalEvents
            )
        }
        let exitCode = process.terminationStatus
        if let failure = finalFailure {
            throw WmlUpdateError(
                code: failure.code,
                message: failure.message,
                exitCode: exitCode,
                events: finalEvents
            )
        }
        if exitCode != 0 {
            let trimmed = finalStderr.trimmingCharacters(in: .whitespacesAndNewlines)
            throw WmlUpdateError(
                code: exitCodeName(exitCode),
                message: trimmed.isEmpty ? "updater exited with code \(exitCode)" : trimmed,
                exitCode: exitCode,
                events: finalEvents
            )
        }
        return Outcome(
            result: finalResult,
            events: finalEvents,
            exitCode: exitCode,
            stderr: finalStderr
        )
    }

    private static func exitCodeName(_ code: Int32) -> String {
        switch code {
        case 2: return "config"
        case 3: return "source"
        case 4: return "integrity"
        case 5: return "install"
        case 6: return "locked"
        case 130: return "cancelled"
        default: return "internal"
        }
    }
}
