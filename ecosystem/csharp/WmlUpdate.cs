// Zero-dependency C# adapter for the WML Update sidecar NDJSON protocol.
//
// Spawns `wml-update --json` with an argv array, parses one JSON object per
// stdout line, exposes the stable error code and checks the process exit code.
// Requires .NET 8+ (System.Text.Json, System.Diagnostics.Process).

using System.Diagnostics;
using System.Text.Json;

namespace WmlUpdateAdapter;

/// <summary>A stable updater failure with its machine-readable code.</summary>
public sealed class WmlUpdateError : Exception
{
    public string Code { get; }
    public int? ExitCode { get; }
    public IReadOnlyList<JsonElement> Events { get; }

    public WmlUpdateError(
        string code,
        string message,
        int? exitCode = null,
        IReadOnlyList<JsonElement>? events = null)
        : base(message)
    {
        Code = string.IsNullOrEmpty(code) ? "internal" : code;
        ExitCode = exitCode;
        Events = events is null ? Array.Empty<JsonElement>() : events.ToArray();
    }
}

/// <summary>Result of a completed updater command.</summary>
public sealed class Outcome
{
    public JsonElement? Result { get; }
    public IReadOnlyList<JsonElement> Events { get; }
    public int ExitCode { get; }
    public string Stderr { get; }

    public Outcome(
        JsonElement? result,
        IReadOnlyList<JsonElement> events,
        int exitCode,
        string stderr)
    {
        Result = result;
        Events = events.ToArray();
        ExitCode = exitCode;
        Stderr = stderr ?? "";
    }

    public string Status
    {
        get
        {
            if (Result is { ValueKind: JsonValueKind.Object } result &&
                result.TryGetProperty("status", out var status) &&
                status.ValueKind == JsonValueKind.String)
            {
                return status.GetString() ?? "";
            }
            return "";
        }
    }

    public string? ResultString(string name)
    {
        if (Result is { ValueKind: JsonValueKind.Object } result &&
            result.TryGetProperty(name, out var value) &&
            value.ValueKind == JsonValueKind.String)
        {
            return value.GetString();
        }
        return null;
    }
}

/// <summary>Zero-dependency C# adapter for the WML Update NDJSON sidecar.</summary>
public static class WmlUpdate
{
    public static Outcome Run(
        string binary,
        string? config = null,
        string command = "check",
        string? currentVersion = null)
    {
        return Run(binary, config, command, currentVersion, null, null, null, null);
    }

    public static Outcome Run(
        string binary,
        string? config,
        string command,
        string? currentVersion,
        IReadOnlyList<string>? extra,
        TimeSpan? timeout,
        IReadOnlyDictionary<string, string>? env,
        Action<JsonElement>? onEvent)
    {
        var psi = new ProcessStartInfo
        {
            FileName = binary,
            UseShellExecute = false,
            RedirectStandardInput = true,
            RedirectStandardOutput = true,
            RedirectStandardError = true,
        };
        if (!string.IsNullOrEmpty(config))
        {
            psi.ArgumentList.Add("--config");
            psi.ArgumentList.Add(config);
        }
        psi.ArgumentList.Add("--json");
        psi.ArgumentList.Add(command);
        if (!string.IsNullOrEmpty(currentVersion))
        {
            psi.ArgumentList.Add("--current-version");
            psi.ArgumentList.Add(currentVersion);
        }
        if (extra is not null)
        {
            foreach (var item in extra)
            {
                psi.ArgumentList.Add(item);
            }
        }
        if (env is not null)
        {
            foreach (var pair in env)
            {
                psi.Environment[pair.Key] = pair.Value;
            }
        }

        Process process;
        try
        {
            process = Process.Start(psi) ??
                throw new InvalidOperationException("process did not start");
        }
        catch (Exception ex)
        {
            throw new WmlUpdateError("config", $"cannot start updater: {ex.Message}");
        }

        using (process)
        {
            try
            {
                process.StandardInput.Close();
            }
            catch (IOException)
            {
                // Process may already have exited.
            }

            var events = new List<JsonElement>();
            JsonElement? result = null;
            string? failureCode = null;
            string? failureMessage = null;

            var stdoutTask = Task.Run(async () =>
            {
                while (await process.StandardOutput.ReadLineAsync() is { } rawLine)
                {
                    var line = rawLine.Trim();
                    if (line.Length == 0)
                    {
                        continue;
                    }
                    JsonDocument doc;
                    try
                    {
                        doc = JsonDocument.Parse(line);
                    }
                    catch (JsonException)
                    {
                        continue;
                    }
                    using (doc)
                    {
                        if (doc.RootElement.ValueKind != JsonValueKind.Object)
                        {
                            continue;
                        }
                        var element = doc.RootElement.Clone();
                        try
                        {
                            onEvent?.Invoke(element);
                        }
                        catch
                        {
                            // A host callback must not break event draining.
                        }
                        if (element.TryGetProperty("type", out var type) &&
                            type.ValueKind == JsonValueKind.String)
                        {
                            var typeText = type.GetString();
                            if (typeText == "result")
                            {
                                if (element.TryGetProperty("data", out var data) &&
                                    data.ValueKind == JsonValueKind.Object)
                                {
                                    result = data.Clone();
                                }
                                events.Add(element);
                            }
                            else if (typeText == "error")
                            {
                                var code = "internal";
                                var message = "updater error";
                                if (element.TryGetProperty("error", out var err) &&
                                    err.ValueKind == JsonValueKind.Object)
                                {
                                    if (err.TryGetProperty("code", out var c) &&
                                        c.ValueKind == JsonValueKind.String)
                                    {
                                        code = c.GetString() ?? "internal";
                                    }
                                    if (err.TryGetProperty("message", out var m) &&
                                        m.ValueKind == JsonValueKind.String)
                                    {
                                        message = m.GetString() ?? "updater error";
                                    }
                                }
                                failureCode = code;
                                failureMessage = message;
                                events.Add(element);
                            }
                            else
                            {
                                events.Add(element);
                            }
                        }
                        else
                        {
                            result = element;
                            events.Add(element);
                        }
                    }
                }
            });

            var stderrTask = process.StandardError.ReadToEndAsync();

            var timedOut = false;
            var waitTask = process.WaitForExitAsync();
            if (timeout is { } limit)
            {
                var completed = Task.WhenAny(waitTask, Task.Delay(limit)).GetAwaiter().GetResult();
                if (completed != waitTask)
                {
                    timedOut = true;
                    try
                    {
                        process.Kill(entireProcessTree: true);
                    }
                    catch
                    {
                        // Process may have exited.
                    }
                }
            }
            waitTask.GetAwaiter().GetResult();
            stdoutTask.GetAwaiter().GetResult();
            var stderr = stderrTask.GetAwaiter().GetResult();

            if (timedOut)
            {
                throw new WmlUpdateError(
                    "cancelled",
                    $"updater timed out after {timeout!.Value.TotalMilliseconds:0}ms",
                    null,
                    events);
            }

            var exitCode = process.ExitCode;
            if (failureCode is not null || exitCode != 0)
            {
                var code = failureCode ?? ExitCodeName(exitCode);
                var message = failureMessage;
                if (string.IsNullOrEmpty(message))
                {
                    var trimmed = stderr.Trim();
                    message = trimmed.Length > 0
                        ? trimmed
                        : $"updater exited with code {exitCode}";
                }
                throw new WmlUpdateError(code, message, exitCode, events);
            }

            return new Outcome(result, events, exitCode, stderr);
        }
    }

    private static string ExitCodeName(int code)
    {
        return code switch
        {
            2 => "config",
            3 => "source",
            4 => "integrity",
            5 => "install",
            6 => "locked",
            130 => "cancelled",
            _ => "internal",
        };
    }
}
