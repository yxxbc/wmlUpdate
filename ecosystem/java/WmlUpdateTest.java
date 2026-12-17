import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Map;

/** Conformance test for the Java adapter. Run with WML_UPDATE_BIN set. */
public final class WmlUpdateTest {
    private static final String GOOD_SHA = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7";
    private static final String ZERO_SHA = "0".repeat(64);
    private static final byte[] ARTIFACT = "file 2.0.0\n".getBytes(StandardCharsets.UTF_8);

    private WmlUpdateTest() {
    }

    public static void main(String[] args) throws Exception {
        String binary = System.getenv("WML_UPDATE_BIN");
        if (binary == null || binary.isEmpty()) {
            throw new IllegalStateException("set WML_UPDATE_BIN to a wml-update binary");
        }
        testNdjsonCheckUpdateRecheck(Path.of(binary));
        testIntegrityErrorIsTyped(Path.of(binary));
        System.out.println("java adapter tests: 2 passed");
    }

    private static String osName() {
        String os = System.getProperty("os.name", "").toLowerCase();
        if (os.contains("mac") || os.contains("darwin")) {
            return "darwin";
        }
        if (os.contains("win")) {
            return "windows";
        }
        return "linux";
    }

    private static String archName() {
        String arch = System.getProperty("os.arch", "").toLowerCase();
        return (arch.contains("aarch64") || arch.contains("arm64")) ? "arm64" : "amd64";
    }

    private static String quote(String value) {
        StringBuilder out = new StringBuilder("\"");
        for (char c : value.toCharArray()) {
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> out.append(c);
            }
        }
        return out.append('"').toString();
    }

    private static String manifest(int port, String sha) {
        return "{"
                + "\"schema_version\":1,"
                + "\"app_id\":\"com.wml.java.test\","
                + "\"channel\":\"stable\","
                + "\"version\":\"2.0.0\","
                + "\"notes\":\"java fixture\","
                + "\"assets\":[{"
                + "\"name\":\"app-2.0.0.bin\","
                + "\"os\":" + quote(osName()) + ","
                + "\"arch\":" + quote(archName()) + ","
                + "\"url\":\"app-2.0.0.bin\","
                + "\"sha256\":" + quote(sha) + ","
                + "\"size\":" + ARTIFACT.length + ","
                + "\"format\":\"raw\""
                + "}]}";
    }

    private static final class Fixture implements AutoCloseable {
        final Path dir;
        final Path config;
        final Path target;
        final HttpServer server;

        Fixture(String tag, String sha, String binary) throws IOException {
            dir = Files.createTempDirectory("wml-java-" + tag + "-");
            target = dir.resolve("app.bin");
            Path state = dir.resolve("state");
            Files.writeString(target, "file 1.0.0\n", StandardCharsets.UTF_8);

            server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
            int port = server.getAddress().getPort();
            server.createContext("/", exchange -> handle(exchange, port, sha));
            server.start();

            String manifestUrl = "http://127.0.0.1:" + port + "/manifest.json";
            config = dir.resolve("updater.json");
            String body = "{\n"
                    + "  \"schema_version\": 1,\n"
                    + "  \"app_id\": \"com.wml.java.test\",\n"
                    + "  \"channel\": \"stable\",\n"
                    + "  \"current_version\": \"1.0.0\",\n"
                    + "  \"source\": {\"type\": \"static\", \"manifest_url\": " + quote(manifestUrl) + "},\n"
                    + "  \"asset_rules\": [{\"os\": " + quote(osName()) + ", \"arch\": " + quote(archName())
                    + ", \"match\": \"app-*.bin\", \"format\": \"raw\"}],\n"
                    + "  \"install\": {\"type\": \"file\", \"path\": " + quote(target.toString())
                    + ", \"keep_backups\": 1},\n"
                    + "  \"state_dir\": " + quote(state.toString()) + ",\n"
                    + "  \"download\": {\"timeout\": \"20s\", \"retries\": 1, \"stall_timeout\": \"4s\"}\n"
                    + "}\n";
            Files.writeString(config, body, StandardCharsets.UTF_8);
        }

        private void handle(HttpExchange exchange, int port, String sha) throws IOException {
            String path = exchange.getRequestURI().getPath();
            int status;
            String type;
            byte[] body;
            if ("/manifest.json".equals(path)) {
                status = 200;
                type = "application/json";
                body = manifest(port, sha).getBytes(StandardCharsets.UTF_8);
            } else if ("/app-2.0.0.bin".equals(path)) {
                status = 200;
                type = "application/octet-stream";
                body = ARTIFACT;
            } else {
                status = 404;
                type = "text/plain";
                body = "not found".getBytes(StandardCharsets.UTF_8);
            }
            exchange.getResponseHeaders().set("Content-Type", type);
            exchange.sendResponseHeaders(status, body.length);
            try (OutputStream output = exchange.getResponseBody()) {
                output.write(body);
            }
        }

        @Override
        public void close() {
            server.stop(0);
            try (var walk = Files.walk(dir)) {
                List<Path> paths = new ArrayList<>();
                walk.forEach(paths::add);
                Collections.reverse(paths);
                for (Path path : paths) {
                    try {
                        Files.deleteIfExists(path);
                    } catch (IOException ignored) {
                        // best effort cleanup
                    }
                }
            } catch (IOException ignored) {
                // best effort cleanup
            }
        }
    }

    private static void testNdjsonCheckUpdateRecheck(Path binary) throws Exception {
        try (Fixture fixture = new Fixture("happy", GOOD_SHA, binary.toString())) {
            List<Object> events = new ArrayList<>();
            WmlUpdate.Outcome check = WmlUpdate.runWith(
                    binary,
                    fixture.config,
                    "check",
                    "1.0.0",
                    List.of(),
                    null,
                    Map.of(),
                    event -> events.add(event));
            require("update_available".equals(check.status()), "check status=" + check.status());
            require("2.0.0".equals(check.result.get("latest_version")), "latest_version mismatch");
            require(!events.isEmpty(), "no events captured");

            WmlUpdate.Outcome update = WmlUpdate.run(binary, fixture.config, "update", "1.0.0");
            require("updated".equals(update.status()), "update status=" + update.status());
            require(Files.readString(fixture.target).equals("file 2.0.0\n"), "installed content mismatch");

            WmlUpdate.Outcome again = WmlUpdate.run(binary, fixture.config, "check", "2.0.0");
            require("up_to_date".equals(again.status()), "recheck status=" + again.status());
        }
    }

    private static void testIntegrityErrorIsTyped(Path binary) throws Exception {
        try (Fixture fixture = new Fixture("integrity", ZERO_SHA, binary.toString())) {
            WmlUpdate.UpdateError error = null;
            try {
                WmlUpdate.run(binary, fixture.config, "update", "1.0.0");
            } catch (WmlUpdate.UpdateError e) {
                error = e;
            }
            require(error != null, "expected UpdateError");
            require("integrity".equals(error.code), "code=" + error.code);
            require(error.exitCode != null && error.exitCode == 4, "exit_code=" + error.exitCode);
            require(!error.events.isEmpty(), "error events missing");
            require(Files.readString(fixture.target).equals("file 1.0.0\n"), "target changed after integrity error");
        }
    }

    private static void require(boolean condition, String message) {
        if (!condition) {
            throw new AssertionError(message);
        }
    }
}
