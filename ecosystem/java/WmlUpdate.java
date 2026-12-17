import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStreamWriter;
import java.io.Writer;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.BlockingQueue;
import java.util.concurrent.LinkedBlockingQueue;
import java.util.concurrent.TimeUnit;
import java.util.function.Consumer;

/**
 * Zero-dependency Java adapter for the WML Update sidecar NDJSON protocol.
 *
 * <p>The adapter spawns {@code wml-update --json} with an argv array, parses one
 * JSON object per stdout line, returns the terminal result and preserves the
 * stable error code plus process exit code. Requires Java 17+.
 */
public final class WmlUpdate {
    private WmlUpdate() {
    }

    /** A stable updater failure with its machine-readable code. */
    public static final class UpdateError extends Exception {
        private static final long serialVersionUID = 1L;
        public final String code;
        public final Integer exitCode;
        public final List<Object> events;

        public UpdateError(String code, String message, Integer exitCode, List<Object> events) {
            super(message);
            this.code = code == null ? "internal" : code;
            this.exitCode = exitCode;
            this.events = List.copyOf(events == null ? List.of() : events);
        }
    }

    /** Result of a completed updater command. */
    public static final class Outcome {
        public final Map<String, Object> result;
        public final List<Object> events;
        public final int exitCode;
        public final String stderr;

        public Outcome(Map<String, Object> result, List<Object> events, int exitCode, String stderr) {
            this.result = result;
            this.events = List.copyOf(events);
            this.exitCode = exitCode;
            this.stderr = stderr == null ? "" : stderr;
        }

        public String status() {
            if (result == null) {
                return "";
            }
            Object value = result.get("status");
            return value instanceof String s ? s : "";
        }
    }

    private static final Object EOF = new Object();

    private static String exitCodeName(int code) {
        return switch (code) {
            case 2 -> "config";
            case 3 -> "source";
            case 4 -> "integrity";
            case 5 -> "install";
            case 6 -> "locked";
            case 130 -> "cancelled";
            default -> "internal";
        };
    }

    /** Run one updater command without a timeout or event callback. */
    public static Outcome run(Path binary, Path config, String command, String currentVersion)
            throws UpdateError {
        return runWith(binary, config, command, currentVersion, List.of(), null, Map.of(), null);
    }

    /**
     * Run one updater command, optionally bounding runtime, overriding environment
     * variables and observing each parsed event.
     */
    public static Outcome runWith(
            Path binary,
            Path config,
            String command,
            String currentVersion,
            List<String> extra,
            Duration timeout,
            Map<String, String> env,
            Consumer<Map<String, Object>> onEvent)
            throws UpdateError {
        List<String> args = new ArrayList<>();
        args.add(binary.toString());
        if (config != null) {
            args.add("--config");
            args.add(config.toString());
        }
        args.add("--json");
        args.add(command);
        if (currentVersion != null) {
            args.add("--current-version");
            args.add(currentVersion);
        }
        if (extra != null) {
            args.addAll(extra);
        }

        ProcessBuilder builder = new ProcessBuilder(args);
        builder.redirectErrorStream(false);
        if (env != null) {
            builder.environment().putAll(env);
        }
        Process process;
        try {
            process = builder.start();
        } catch (IOException e) {
            throw new UpdateError("config", "cannot start updater: " + e.getMessage(), null, List.of());
        }
        try (Writer stdin = new OutputStreamWriter(process.getOutputStream(), StandardCharsets.UTF_8)) {
            // Close stdin immediately: the sidecar does not read commands from stdin.
        } catch (IOException ignored) {
            // Process may already have exited.
        }

        BlockingQueue<Object> lines = new LinkedBlockingQueue<>();
        Thread stdoutThread = new Thread(() -> {
            try (BufferedReader reader = new BufferedReader(
                    new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = reader.readLine()) != null) {
                    try {
                        lines.put(line);
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        break;
                    }
                }
            } catch (IOException ignored) {
                // Stream closed after cancellation or process exit.
            } finally {
                try {
                    lines.put(EOF);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                }
            }
        }, "wml-stdout");
        stdoutThread.setDaemon(true);

        StringBuilder stderrBuffer = new StringBuilder();
        Thread stderrThread = new Thread(() -> {
            try (BufferedReader reader = new BufferedReader(
                    new InputStreamReader(process.getErrorStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = reader.readLine()) != null) {
                    stderrBuffer.append(line).append('\n');
                }
            } catch (IOException ignored) {
                // Stream closed after cancellation or process exit.
            }
        }, "wml-stderr");
        stderrThread.setDaemon(true);
        stdoutThread.start();
        stderrThread.start();

        long deadline = timeout == null ? Long.MAX_VALUE : System.nanoTime() + timeout.toNanos();
        List<Object> events = new ArrayList<>();
        Map<String, Object> result = null;
        String[] failure = null;
        boolean timedOut = false;

        while (true) {
            Object item;
            try {
                if (timeout == null) {
                    item = lines.take();
                } else {
                    long remaining = deadline - System.nanoTime();
                    if (remaining <= 0) {
                        timedOut = true;
                        break;
                    }
                    item = lines.poll(remaining, TimeUnit.NANOSECONDS);
                    if (item == null) {
                        timedOut = true;
                        break;
                    }
                }
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                process.destroyForcibly();
                throw new UpdateError("cancelled", "interrupted while reading events", null, events);
            }
            if (item == EOF) {
                break;
            }
            String line = ((String) item).trim();
            if (line.isEmpty()) {
                continue;
            }
            Object parsed;
            try {
                parsed = Json.parse(line);
            } catch (RuntimeException e) {
                continue;
            }
            if (!(parsed instanceof Map<?, ?>)) {
                continue;
            }
            @SuppressWarnings("unchecked")
            Map<String, Object> obj = (Map<String, Object>) parsed;
            if (onEvent != null) {
                try {
                    onEvent.accept(obj);
                } catch (RuntimeException ignored) {
                    // A host callback must not break event draining.
                }
            }
            Object type = obj.get("type");
            if ("result".equals(type)) {
                Object data = obj.get("data");
                if (data instanceof Map<?, ?>) {
                    @SuppressWarnings("unchecked")
                    Map<String, Object> map = (Map<String, Object>) data;
                    result = map;
                }
                events.add(obj);
            } else if ("error".equals(type)) {
                String code = "internal";
                String message = "updater error";
                Object errObj = obj.get("error");
                if (errObj instanceof Map<?, ?> err) {
                    if (err.get("code") instanceof String s) {
                        code = s;
                    }
                    if (err.get("message") instanceof String s) {
                        message = s;
                    }
                }
                failure = new String[] {code, message};
                events.add(obj);
            } else if (type == null || "".equals(type)) {
                result = obj;
                events.add(obj);
            } else {
                events.add(obj);
            }
        }

        if (timedOut) {
            process.destroyForcibly();
            waitQuietly(process);
            joinQuietly(stdoutThread);
            joinQuietly(stderrThread);
            throw new UpdateError(
                    "cancelled",
                    "updater timed out after " + timeout.toMillis() + "ms",
                    null,
                    events);
        }

        int exitCode;
        try {
            exitCode = process.waitFor();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            process.destroyForcibly();
            throw new UpdateError("cancelled", "interrupted while waiting for updater", null, events);
        }
        joinQuietly(stdoutThread);
        joinQuietly(stderrThread);
        String stderr = stderrBuffer.toString();

        if (failure != null || exitCode != 0) {
            String code = failure != null ? failure[0] : exitCodeName(exitCode);
            String message;
            if (failure != null) {
                message = failure[1];
            } else if (!stderr.trim().isEmpty()) {
                message = stderr.trim();
            } else {
                message = "updater exited with code " + exitCode;
            }
            throw new UpdateError(code, message, exitCode, events);
        }
        return new Outcome(result, events, exitCode, stderr);
    }

    private static void waitQuietly(Process process) {
        try {
            process.waitFor(5, TimeUnit.SECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    private static void joinQuietly(Thread thread) {
        try {
            thread.join(1000);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    /** Minimal JSON parser sufficient for the sidecar event protocol. */
    static final class Json {
        private final String src;
        private int pos;

        private Json(String src) {
            this.src = src;
        }

        static Object parse(String text) {
            Json parser = new Json(text);
            parser.skipWs();
            Object value = parser.value();
            parser.skipWs();
            if (parser.pos != parser.src.length()) {
                throw new IllegalArgumentException("trailing data at " + parser.pos);
            }
            return value;
        }

        private void skipWs() {
            while (pos < src.length()) {
                char c = src.charAt(pos);
                if (c == ' ' || c == '\n' || c == '\r' || c == '\t') {
                    pos++;
                } else {
                    break;
                }
            }
        }

        private Object value() {
            skipWs();
            if (pos >= src.length()) {
                throw new IllegalArgumentException("unexpected end of JSON");
            }
            char c = src.charAt(pos);
            return switch (c) {
                case '{' -> object();
                case '[' -> array();
                case '"' -> string();
                case 't' -> literal("true", Boolean.TRUE);
                case 'f' -> literal("false", Boolean.FALSE);
                case 'n' -> literal("null", null);
                default -> number();
            };
        }

        private Object literal(String word, Object value) {
            if (src.startsWith(word, pos)) {
                pos += word.length();
                return value;
            }
            throw new IllegalArgumentException("invalid literal at " + pos);
        }

        private Map<String, Object> object() {
            pos++;
            Map<String, Object> map = new LinkedHashMap<>();
            skipWs();
            if (pos < src.length() && src.charAt(pos) == '}') {
                pos++;
                return map;
            }
            while (true) {
                skipWs();
                if (pos >= src.length() || src.charAt(pos) != '"') {
                    throw new IllegalArgumentException("expected object key at " + pos);
                }
                String key = string();
                skipWs();
                if (pos >= src.length() || src.charAt(pos) != ':') {
                    throw new IllegalArgumentException("expected ':' at " + pos);
                }
                pos++;
                map.put(key, value());
                skipWs();
                if (pos >= src.length()) {
                    throw new IllegalArgumentException("unterminated object");
                }
                char next = src.charAt(pos++);
                if (next == '}') {
                    return map;
                }
                if (next != ',') {
                    throw new IllegalArgumentException("expected ',' or '}' at " + (pos - 1));
                }
            }
        }

        private List<Object> array() {
            pos++;
            List<Object> items = new ArrayList<>();
            skipWs();
            if (pos < src.length() && src.charAt(pos) == ']') {
                pos++;
                return items;
            }
            while (true) {
                items.add(value());
                skipWs();
                if (pos >= src.length()) {
                    throw new IllegalArgumentException("unterminated array");
                }
                char next = src.charAt(pos++);
                if (next == ']') {
                    return items;
                }
                if (next != ',') {
                    throw new IllegalArgumentException("expected ',' or ']' at " + (pos - 1));
                }
            }
        }

        private String string() {
            pos++;
            StringBuilder out = new StringBuilder();
            while (pos < src.length()) {
                char c = src.charAt(pos++);
                if (c == '"') {
                    return out.toString();
                }
                if (c != '\\') {
                    out.append(c);
                    continue;
                }
                if (pos >= src.length()) {
                    throw new IllegalArgumentException("unterminated escape");
                }
                char escaped = src.charAt(pos++);
                switch (escaped) {
                    case '"' -> out.append('"');
                    case '\\' -> out.append('\\');
                    case '/' -> out.append('/');
                    case 'b' -> out.append('\b');
                    case 'f' -> out.append('\f');
                    case 'n' -> out.append('\n');
                    case 'r' -> out.append('\r');
                    case 't' -> out.append('\t');
                    case 'u' -> {
                        if (pos + 4 > src.length()) {
                            throw new IllegalArgumentException("short unicode escape");
                        }
                        out.append((char) Integer.parseInt(src.substring(pos, pos + 4), 16));
                        pos += 4;
                    }
                    default -> throw new IllegalArgumentException("invalid escape at " + (pos - 1));
                }
            }
            throw new IllegalArgumentException("unterminated string");
        }

        private Object number() {
            int start = pos;
            if (pos < src.length() && src.charAt(pos) == '-') {
                pos++;
            }
            while (pos < src.length() && Character.isDigit(src.charAt(pos))) {
                pos++;
            }
            if (pos < src.length() && src.charAt(pos) == '.') {
                pos++;
                while (pos < src.length() && Character.isDigit(src.charAt(pos))) {
                    pos++;
                }
            }
            if (pos < src.length() && (src.charAt(pos) == 'e' || src.charAt(pos) == 'E')) {
                pos++;
                if (pos < src.length() && (src.charAt(pos) == '+' || src.charAt(pos) == '-')) {
                    pos++;
                }
                while (pos < src.length() && Character.isDigit(src.charAt(pos))) {
                    pos++;
                }
            }
            if (start == pos) {
                throw new IllegalArgumentException("invalid number at " + start);
            }
            return Double.parseDouble(src.substring(start, pos));
        }
    }
}
