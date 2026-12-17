// Conformance test for the C# adapter.
// Usage: WML_UPDATE_BIN=/path/to/wml-update dotnet run --project ecosystem/csharp/WmlUpdateTest.csproj -c Release

using System.Net;
using System.Net.Sockets;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;
using WmlUpdateAdapter;

const string GoodSha = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7";
var zeroSha = new string('0', 64);
var artifact = Encoding.UTF8.GetBytes("file 2.0.0\n");

var binary = Environment.GetEnvironmentVariable("WML_UPDATE_BIN");
if (string.IsNullOrEmpty(binary))
{
    throw new InvalidOperationException("set WML_UPDATE_BIN to a wml-update binary");
}

var osName = RuntimeInformation.IsOSPlatform(OSPlatform.OSX) ? "darwin"
    : RuntimeInformation.IsOSPlatform(OSPlatform.Windows) ? "windows"
    : "linux";
var arch = RuntimeInformation.ProcessArchitecture == Architecture.Arm64 ? "arm64" : "amd64";

TestNdjsonCheckUpdateRecheck();
TestIntegrityErrorIsTyped();
Console.WriteLine("csharp adapter tests: 2 passed");

string Manifest(int port, string sha) =>
    "{" +
    "\"schema_version\":1," +
    "\"app_id\":\"com.wml.csharp.test\"," +
    "\"channel\":\"stable\"," +
    "\"version\":\"2.0.0\"," +
    "\"notes\":\"csharp fixture\"," +
    "\"assets\":[{" +
    "\"name\":\"app-2.0.0.bin\"," +
    $"\"os\":\"{osName}\"," +
    $"\"arch\":\"{arch}\"," +
    "\"url\":\"app-2.0.0.bin\"," +
    $"\"sha256\":\"{sha}\"," +
    $"\"size\":{artifact.Length}," +
    "\"format\":\"raw\"" +
    "}]}";

(int Port, CancellationTokenSource Cts, Task ServerTask) StartServer(string sha)
{
    var listener = new TcpListener(IPAddress.Loopback, 0);
    listener.Start();
    var port = ((IPEndPoint)listener.LocalEndpoint).Port;
    var cts = new CancellationTokenSource();
    var manifestBody = Manifest(port, sha);
    var serverTask = Task.Run(async () =>
    {
        while (!cts.IsCancellationRequested)
        {
            TcpClient client;
            try
            {
                client = await listener.AcceptTcpClientAsync(cts.Token);
            }
            catch (OperationCanceledException)
            {
                break;
            }
            catch (ObjectDisposedException)
            {
                break;
            }
            catch (SocketException)
            {
                break;
            }
            using (client)
            {
                using var stream = client.GetStream();
                using var reader = new StreamReader(stream, Encoding.UTF8, false, 4096, leaveOpen: true);
                var requestLine = await reader.ReadLineAsync();
                string path = "/";
                if (!string.IsNullOrEmpty(requestLine))
                {
                    var parts = requestLine.Split(' ');
                    if (parts.Length >= 2)
                    {
                        path = parts[1];
                    }
                }
                while (true)
                {
                    var header = await reader.ReadLineAsync();
                    if (string.IsNullOrEmpty(header))
                    {
                        break;
                    }
                }
                string status;
                string contentType;
                byte[] body;
                if (path == "/manifest.json")
                {
                    status = "200 OK";
                    contentType = "application/json";
                    body = Encoding.UTF8.GetBytes(manifestBody);
                }
                else if (path == "/app-2.0.0.bin")
                {
                    status = "200 OK";
                    contentType = "application/octet-stream";
                    body = artifact;
                }
                else
                {
                    status = "404 Not Found";
                    contentType = "text/plain";
                    body = Encoding.UTF8.GetBytes("not found");
                }
                var headerText =
                    $"HTTP/1.1 {status}\r\nContent-Type: {contentType}\r\nContent-Length: {body.Length}\r\nConnection: close\r\n\r\n";
                var headerBytes = Encoding.ASCII.GetBytes(headerText);
                await stream.WriteAsync(headerBytes, cts.Token);
                await stream.WriteAsync(body, cts.Token);
                await stream.FlushAsync(cts.Token);
            }
        }
    });
    return (port, cts, serverTask);
}

Fixture CreateFixture(string tag, string sha)
{
    var dir = Directory.CreateTempSubdirectory($"wml-csharp-{tag}-");
    var server = StartServer(sha);
    var target = Path.Combine(dir.FullName, "app.bin");
    var state = Path.Combine(dir.FullName, "state");
    File.WriteAllText(target, "file 1.0.0\n");
    var configObject = new Dictionary<string, object?>
    {
        ["schema_version"] = 1,
        ["app_id"] = "com.wml.csharp.test",
        ["channel"] = "stable",
        ["current_version"] = "1.0.0",
        ["source"] = new Dictionary<string, object?>
        {
            ["type"] = "static",
            ["manifest_url"] = $"http://127.0.0.1:{server.Port}/manifest.json",
        },
        ["asset_rules"] = new[]
        {
            new Dictionary<string, object?>
            {
                ["os"] = osName,
                ["arch"] = arch,
                ["match"] = "app-*.bin",
                ["format"] = "raw",
            },
        },
        ["install"] = new Dictionary<string, object?>
        {
            ["type"] = "file",
            ["path"] = target,
            ["keep_backups"] = 1,
        },
        ["state_dir"] = state,
        ["download"] = new Dictionary<string, object?>
        {
            ["timeout"] = "20s",
            ["retries"] = 1,
            ["stall_timeout"] = "4s",
        },
    };
    var config = Path.Combine(dir.FullName, "updater.json");
    File.WriteAllText(config, JsonSerializer.Serialize(configObject));
    return new Fixture(dir.FullName, config, target, server.Cts, server.ServerTask);
}

void TestNdjsonCheckUpdateRecheck()
{
    var fixture = CreateFixture("happy", GoodSha);
    try
    {
        var seen = 0;
        var check = WmlUpdate.Run(binary!, fixture.Config, "check", "1.0.0", null, null, null, _ => seen++);
        Require(check.Status == "update_available", $"check status={check.Status}");
        Require(check.ResultString("latest_version") == "2.0.0", "latest version mismatch");
        Require(seen > 0, "missing events");

        var update = WmlUpdate.Run(binary!, fixture.Config, "update", "1.0.0");
        Require(update.Status == "updated", $"update status={update.Status}");
        Require(File.ReadAllText(fixture.Target) == "file 2.0.0\n", "installed content mismatch");

        var again = WmlUpdate.Run(binary!, fixture.Config, "check", "2.0.0");
        Require(again.Status == "up_to_date", $"recheck status={again.Status}");
    }
    finally
    {
        fixture.Dispose();
    }
}

void TestIntegrityErrorIsTyped()
{
    var fixture = CreateFixture("integrity", zeroSha);
    try
    {
        WmlUpdateError? error = null;
        try
        {
            WmlUpdate.Run(binary!, fixture.Config, "update", "1.0.0");
        }
        catch (WmlUpdateError ex)
        {
            error = ex;
        }
        Require(error is not null, "expected WmlUpdateError");
        Require(error!.Code == "integrity", $"code={error.Code}");
        Require(error.ExitCode == 4, $"exitCode={error.ExitCode}");
        Require(error.Events.Count > 0, "error events missing");
        Require(File.ReadAllText(fixture.Target) == "file 1.0.0\n", "target changed after integrity error");
    }
    finally
    {
        fixture.Dispose();
    }
}

static void Require(bool condition, string message)
{
    if (!condition)
    {
        throw new Exception($"ASSERT FAILED: {message}");
    }
}

readonly struct Fixture : IDisposable
{
    public string Dir { get; }
    public string Config { get; }
    public string Target { get; }
    private readonly CancellationTokenSource _cts;
    private readonly Task _serverTask;

    public Fixture(string dir, string config, string target, CancellationTokenSource cts, Task serverTask)
    {
        Dir = dir;
        Config = config;
        Target = target;
        _cts = cts;
        _serverTask = serverTask;
    }

    public void Dispose()
    {
        _cts.Cancel();
        _cts.Dispose();
        try
        {
            _serverTask.Wait(TimeSpan.FromSeconds(2));
        }
        catch
        {
            // best effort
        }
        try
        {
            Directory.Delete(Dir, recursive: true);
        }
        catch
        {
            // best effort cleanup
        }
    }
}
