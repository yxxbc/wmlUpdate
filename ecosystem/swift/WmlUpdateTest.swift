import Foundation

#if canImport(Darwin)
import Darwin
#else
import Glibc
#endif

let GOOD_SHA = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7"
let ZERO_SHA = String(repeating: "0", count: 64)
let ARTIFACT = Data("file 2.0.0\n".utf8)

func require(_ condition: @autoclosure () -> Bool, _ message: String) throws {
    if !condition() {
        throw NSError(domain: "WmlUpdateTest", code: 1, userInfo: [NSLocalizedDescriptionKey: message])
    }
}

func platformNames() -> (String, String) {
    #if os(macOS)
    let osName = "darwin"
    #elseif os(Windows)
    let osName = "windows"
    #else
    let osName = "linux"
    #endif
    #if arch(arm64)
    let arch = "arm64"
    #else
    let arch = "amd64"
    #endif
    return (osName, arch)
}

final class MockServer {
    private let fd: Int32
    let port: UInt16
    private let manifestBody: String
    private let lock = NSLock()
    private var storedRequests: [String] = []
    private var running = true

    init(sha: String) throws {
        #if canImport(Darwin)
        let streamType: Int32 = SOCK_STREAM
        #else
        let streamType = Int32(SOCK_STREAM.rawValue)
        #endif
        let sock = socket(AF_INET, streamType, 0)
        guard sock >= 0 else {
            throw NSError(domain: "MockServer", code: 1)
        }
        var yes: Int32 = 1
        setsockopt(sock, SOL_SOCKET, SO_REUSEADDR, &yes, socklen_t(MemoryLayout<Int32>.size))
        var addr = sockaddr_in()
        #if canImport(Darwin)
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        #endif
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = 0
        addr.sin_addr = in_addr(s_addr: inet_addr("127.0.0.1"))
        let bound = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(sock, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        guard bound == 0 else {
            close(sock)
            throw NSError(domain: "MockServer bind", code: Int(errno))
        }
        guard listen(sock, 16) == 0 else {
            close(sock)
            throw NSError(domain: "MockServer listen", code: Int(errno))
        }
        var actual = sockaddr_in()
        var length = socklen_t(MemoryLayout<sockaddr_in>.size)
        _ = withUnsafeMutablePointer(to: &actual) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                getsockname(sock, $0, &length)
            }
        }
        fd = sock
        port = UInt16(bigEndian: actual.sin_port)
        let (osName, arch) = platformNames()
        manifestBody = """
        {"schema_version":1,"app_id":"com.wml.swift.test","channel":"stable","version":"2.0.0","notes":"swift fixture","assets":[{"name":"app-2.0.0.bin","os":"\(osName)","arch":"\(arch)","url":"app-2.0.0.bin","sha256":"\(sha)","size":\(ARTIFACT.count),"format":"raw"}]}
        """
        Thread.detachNewThread { [weak self] in
            self?.serve()
        }
    }

    private func serve() {
        while true {
            var clientAddr = sockaddr_in()
            var length = socklen_t(MemoryLayout<sockaddr_in>.size)
            let client = withUnsafeMutablePointer(to: &clientAddr) {
                $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                    accept(fd, $0, &length)
                }
            }
            if client < 0 {
                if !running { break }
                continue
            }
            handle(client)
        }
    }

    private func handle(_ client: Int32) {
        defer { close(client) }
        var buffer = [UInt8](repeating: 0, count: 4096)
        let count = recv(client, &buffer, buffer.count, 0)
        guard count > 0 else { return }
        let request = String(decoding: buffer[0..<count], as: UTF8.self)
        let path = request.split(separator: " ").dropFirst().first.map(String.init) ?? "/"
        lock.lock()
        storedRequests.append(path)
        lock.unlock()
        let status: String
        let contentType: String
        let body: Data
        if path == "/manifest.json" {
            status = "200 OK"
            contentType = "application/json"
            body = Data(manifestBody.utf8)
        } else if path == "/app-2.0.0.bin" {
            status = "200 OK"
            contentType = "application/octet-stream"
            body = ARTIFACT
        } else {
            status = "404 Not Found"
            contentType = "text/plain"
            body = Data("not found".utf8)
        }
        let header = "HTTP/1.1 \(status)\r\nContent-Type: \(contentType)\r\nContent-Length: \(body.count)\r\nConnection: close\r\n\r\n"
        var response = Data(header.utf8)
        response.append(body)
        response.withUnsafeBytes { raw in
            _ = send(client, raw.baseAddress, response.count, 0)
        }
    }

    var requests: [String] {
        lock.lock()
        defer { lock.unlock() }
        return storedRequests
    }

    func stop() {
        running = false
        close(fd)
    }
}

final class Fixture {
    let dir: URL
    let config: String
    let target: String
    let server: MockServer

    init(tag: String, sha: String) throws {
        dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("wml-swift-\(tag)-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        server = try MockServer(sha: sha)
        target = dir.appendingPathComponent("app.bin").path
        let state = dir.appendingPathComponent("state").path
        try Data("file 1.0.0\n".utf8).write(to: URL(fileURLWithPath: target))
        let (osName, arch) = platformNames()
        let configObject: [String: Any] = [
            "schema_version": 1,
            "app_id": "com.wml.swift.test",
            "channel": "stable",
            "current_version": "1.0.0",
            "source": [
                "type": "static",
                "manifest_url": "http://127.0.0.1:\(server.port)/manifest.json",
            ],
            "asset_rules": [
                ["os": osName, "arch": arch, "match": "app-*.bin", "format": "raw"],
            ],
            "install": ["type": "file", "path": target, "keep_backups": 1],
            "state_dir": state,
            "download": ["timeout": "20s", "retries": 1, "stall_timeout": "4s"],
        ]
        let data = try JSONSerialization.data(withJSONObject: configObject)
        config = dir.appendingPathComponent("updater.json").path
        try data.write(to: URL(fileURLWithPath: config))
    }

    deinit {
        server.stop()
        try? FileManager.default.removeItem(at: dir)
    }
}

@main
struct WmlUpdateTest {
    static func main() throws {
        guard let binary = ProcessInfo.processInfo.environment["WML_UPDATE_BIN"], !binary.isEmpty else {
            throw NSError(
                domain: "WmlUpdateTest",
                code: 2,
                userInfo: [NSLocalizedDescriptionKey: "set WML_UPDATE_BIN to a wml-update binary"]
            )
        }
        try testNdjson(binary: binary)
        try testIntegrity(binary: binary)
        print("swift adapter tests: 2 passed")
    }

    static func testNdjson(binary: String) throws {
        let fixture = try Fixture(tag: "happy", sha: GOOD_SHA)
        var seen: [[String: Any]] = []
        let check = try WmlUpdate.run(
            binary: binary,
            config: fixture.config,
            command: "check",
            currentVersion: "1.0.0",
            onEvent: { seen.append($0) }
        )
        try require(check.status == "update_available", "check status=\(check.status)")
        try require((check.result?["latest_version"] as? String) == "2.0.0", "latest version mismatch")
        try require(!seen.isEmpty, "missing events")

        let update = try WmlUpdate.run(
            binary: binary,
            config: fixture.config,
            command: "update",
            currentVersion: "1.0.0"
        )
        try require(update.status == "updated", "update status=\(update.status)")
        let content = try Data(contentsOf: URL(fileURLWithPath: fixture.target))
        try require(content == ARTIFACT, "installed content mismatch")
        try require(fixture.server.requests.contains("/app-2.0.0.bin"), "artifact not downloaded")

        let again = try WmlUpdate.run(
            binary: binary,
            config: fixture.config,
            command: "check",
            currentVersion: "2.0.0"
        )
        try require(again.status == "up_to_date", "recheck status=\(again.status)")
    }

    static func testIntegrity(binary: String) throws {
        let fixture = try Fixture(tag: "integrity", sha: ZERO_SHA)
        var caught: WmlUpdateError?
        do {
            _ = try WmlUpdate.run(
                binary: binary,
                config: fixture.config,
                command: "update",
                currentVersion: "1.0.0"
            )
        } catch let error as WmlUpdateError {
            caught = error
        }
        let error = try XCTUnwrap(caught)
        try require(error.code == "integrity", "code=\(error.code)")
        try require(error.exitCode == 4, "exitCode=\(String(describing: error.exitCode))")
        let content = try Data(contentsOf: URL(fileURLWithPath: fixture.target))
        try require(content == Data("file 1.0.0\n".utf8), "target changed after integrity error")
    }

    static func XCTUnwrap<T>(_ value: T?) throws -> T {
        guard let value = value else {
            throw NSError(domain: "WmlUpdateTest", code: 3, userInfo: [NSLocalizedDescriptionKey: "unexpected nil"])
        }
        return value
    }
}
