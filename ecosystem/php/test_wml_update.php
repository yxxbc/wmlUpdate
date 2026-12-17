<?php

declare(strict_types=1);

require __DIR__ . '/WmlUpdate.php';

use WmlUpdate\Client;
use WmlUpdate\UpdateError;

$binary = getenv('WML_UPDATE_BIN');
if (!is_string($binary) || $binary === '') {
    fwrite(STDERR, "set WML_UPDATE_BIN to a wml-update binary\n");
    exit(2);
}

const ARTIFACT = "file 2.0.0\n";
const GOOD_SHA = '6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7';

function requireOk(bool $condition, string $message): void
{
    if (!$condition) {
        throw new RuntimeException('ASSERT FAILED: ' . $message);
    }
}

function platform_names(): array
{
    $os = match (PHP_OS_FAMILY) {
        'Darwin' => 'darwin',
        'Windows' => 'windows',
        default => 'linux',
    };
    $machine = strtolower(php_uname('m'));
    $arch = (str_contains($machine, 'arm64') || str_contains($machine, 'aarch64')) ? 'arm64' : 'amd64';
    return [$os, $arch];
}

function rmTree(string $dir): void
{
    if (!is_dir($dir)) {
        return;
    }
    foreach (scandir($dir) ?: [] as $entry) {
        if ($entry === '.' || $entry === '..') {
            continue;
        }
        $path = $dir . DIRECTORY_SEPARATOR . $entry;
        if (is_dir($path)) {
            rmTree($path);
        } else {
            @unlink($path);
        }
    }
    @rmdir($dir);
}

/** @return array{pid:int, config:string, target:string, dir:string} */
function createFixture(string $tag, string $sha): array
{
    [$os, $arch] = platform_names();
    $server = stream_socket_server('tcp://127.0.0.1:0', $errno, $errstr);
    if ($server === false) {
        throw new RuntimeException("bind mock feed: $errstr");
    }
    $name = stream_socket_get_name($server, false);
    $parts = explode(':', $name);
    $port = (int) end($parts);

    $manifest = json_encode([
        'schema_version' => 1,
        'app_id' => 'com.wml.php.test',
        'channel' => 'stable',
        'version' => '2.0.0',
        'notes' => 'php fixture',
        'assets' => [[
            'name' => 'app-2.0.0.bin',
            'os' => $os,
            'arch' => $arch,
            'url' => 'app-2.0.0.bin',
            'sha256' => $sha,
            'size' => strlen(ARTIFACT),
            'format' => 'raw',
        ]],
    ], JSON_THROW_ON_ERROR);

    $pid = pcntl_fork();
    if ($pid === -1) {
        throw new RuntimeException('fork failed');
    }
    if ($pid === 0) {
        while (($client = @stream_socket_accept($server, -1)) !== false) {
            $request = fgets($client) ?: '';
            while (($line = fgets($client)) !== false && $line !== "\r\n" && $line !== "\n") {
                // drain headers
            }
            $path = explode(' ', trim($request))[1] ?? '/';
            if ($path === '/manifest.json') {
                $status = '200 OK';
                $type = 'application/json';
                $body = $manifest;
            } elseif ($path === '/app-2.0.0.bin') {
                $status = '200 OK';
                $type = 'application/octet-stream';
                $body = ARTIFACT;
            } else {
                $status = '404 Not Found';
                $type = 'text/plain';
                $body = 'not found';
            }
            fwrite($client, "HTTP/1.1 {$status}\r\nContent-Type: {$type}\r\nContent-Length: " . strlen($body) . "\r\nConnection: close\r\n\r\n" . $body);
            fclose($client);
        }
        exit(0);
    }
    fclose($server);

    $dir = sys_get_temp_dir() . DIRECTORY_SEPARATOR . 'wml-php-' . $tag . '-' . bin2hex(random_bytes(4));
    if (!mkdir($dir, 0700, true)) {
        throw new RuntimeException("create temp dir: $dir");
    }
    $target = $dir . DIRECTORY_SEPARATOR . 'app.bin';
    $state = $dir . DIRECTORY_SEPARATOR . 'state';
    file_put_contents($target, "file 1.0.0\n");
    $configPath = $dir . DIRECTORY_SEPARATOR . 'updater.json';
    $config = [
        'schema_version' => 1,
        'app_id' => 'com.wml.php.test',
        'channel' => 'stable',
        'current_version' => '1.0.0',
        'source' => [
            'type' => 'static',
            'manifest_url' => "http://127.0.0.1:{$port}/manifest.json",
        ],
        'asset_rules' => [[
            'os' => $os,
            'arch' => $arch,
            'match' => 'app-*.bin',
            'format' => 'raw',
        ]],
        'install' => [
            'type' => 'file',
            'path' => $target,
            'keep_backups' => 1,
        ],
        'state_dir' => $state,
        'download' => [
            'timeout' => '20s',
            'retries' => 1,
            'stall_timeout' => '4s',
        ],
    ];
    file_put_contents($configPath, json_encode($config, JSON_PRETTY_PRINT | JSON_THROW_ON_ERROR));
    return ['pid' => $pid, 'config' => $configPath, 'target' => $target, 'dir' => $dir];
}

function stopFixture(array $fixture): void
{
    if (!empty($fixture['pid'])) {
        posix_kill($fixture['pid'], 15);
        pcntl_waitpid($fixture['pid'], $status);
    }
    if (!empty($fixture['dir'])) {
        rmTree($fixture['dir']);
    }
}

function testNdjsonCheckUpdateRecheck(string $binary): void
{
    $fixture = createFixture('happy', GOOD_SHA);
    try {
        $seen = 0;
        $check = Client::run($binary, $fixture['config'], 'check', '1.0.0', [], null, [], function (array $event) use (&$seen): void {
            $seen++;
        });
        requireOk($check->status() === 'update_available', 'check status=' . $check->status());
        requireOk($check->resultString('latest_version') === '2.0.0', 'latest version mismatch');
        requireOk($seen > 0, 'missing events');

        $update = Client::run($binary, $fixture['config'], 'update', '1.0.0');
        requireOk($update->status() === 'updated', 'update status=' . $update->status());
        requireOk(file_get_contents($fixture['target']) === ARTIFACT, 'installed content mismatch');

        $again = Client::run($binary, $fixture['config'], 'check', '2.0.0');
        requireOk($again->status() === 'up_to_date', 'recheck status=' . $again->status());
    } finally {
        stopFixture($fixture);
    }
}

function testIntegrityErrorIsTyped(string $binary): void
{
    $fixture = createFixture('integrity', str_repeat('0', 64));
    try {
        $error = null;
        try {
            Client::run($binary, $fixture['config'], 'update', '1.0.0');
        } catch (UpdateError $caught) {
            $error = $caught;
        }
        requireOk($error instanceof UpdateError, 'expected UpdateError');
        requireOk($error->code() === 'integrity', 'code=' . $error->code());
        requireOk($error->exitCode === 4, 'exitCode=' . var_export($error->exitCode, true));
        requireOk(count($error->events) > 0, 'error events missing');
        requireOk(file_get_contents($fixture['target']) === "file 1.0.0\n", 'target changed after integrity error');
    } finally {
        stopFixture($fixture);
    }
}

testNdjsonCheckUpdateRecheck($binary);
testIntegrityErrorIsTyped($binary);
echo "php adapter tests: 2 passed\n";
