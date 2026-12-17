<?php

declare(strict_types=1);

// Zero-dependency PHP 8.1+ adapter for the WML Update sidecar NDJSON protocol.
// Uses proc_open with an argv array, non-blocking streams and json_decode.
// HTTP/SSE client support is planned.

namespace WmlUpdate;

use JsonException;
use RuntimeException;
use Throwable;

final class UpdateError extends RuntimeException
{
    /** @param array<int, array<string, mixed>> $events */
    public function __construct(
        public readonly string $errorCode,
        string $message,
        public readonly ?int $exitCode = null,
        public readonly array $events = []
    ) {
        parent::__construct($message);
    }

    public function code(): string
    {
        return $this->errorCode;
    }
}

final class Outcome
{
    /**
     * @param array<string, mixed>|null $result
     * @param array<int, array<string, mixed>> $events
     */
    public function __construct(
        public readonly ?array $result,
        public readonly array $events,
        public readonly int $exitCode,
        public readonly string $stderr
    ) {
    }

    public function status(): string
    {
        return is_array($this->result) && isset($this->result['status']) && is_string($this->result['status'])
            ? $this->result['status']
            : '';
    }

    public function resultString(string $key): ?string
    {
        return is_array($this->result) && isset($this->result[$key]) && is_string($this->result[$key])
            ? $this->result[$key]
            : null;
    }
}

final class Client
{
    private const EXIT_CODES = [
        2 => 'config',
        3 => 'source',
        4 => 'integrity',
        5 => 'install',
        6 => 'locked',
        130 => 'cancelled',
    ];

    private static function exitCodeName(int $code): string
    {
        return self::EXIT_CODES[$code] ?? 'internal';
    }

    /**
     * Run one updater command and return its terminal result.
     *
     * @param list<string> $extra
     * @param array<string, string> $env
     * @param callable(array<string, mixed>): void|null $onEvent
     */
    public static function run(
        string $binary,
        ?string $config = null,
        string $command = 'check',
        ?string $currentVersion = null,
        array $extra = [],
        ?float $timeout = null,
        array $env = [],
        ?callable $onEvent = null
    ): Outcome {
        $argv = [$binary];
        if ($config !== null) {
            $argv[] = '--config';
            $argv[] = $config;
        }
        $argv[] = '--json';
        $argv[] = $command;
        if ($currentVersion !== null) {
            $argv[] = '--current-version';
            $argv[] = $currentVersion;
        }
        foreach ($extra as $item) {
            $argv[] = (string) $item;
        }

        $baseEnv = getenv();
        if (!is_array($baseEnv)) {
            $baseEnv = [];
        }
        $mergedEnv = $baseEnv;
        foreach ($env as $key => $value) {
            $mergedEnv[(string) $key] = (string) $value;
        }

        $descriptors = [
            0 => ['pipe', 'r'],
            1 => ['pipe', 'w'],
            2 => ['pipe', 'w'],
        ];
        $pipes = [];
        $process = @proc_open($argv, $descriptors, $pipes, null, $mergedEnv);
        if (!is_resource($process)) {
            throw new UpdateError('config', 'cannot start updater');
        }
        fclose($pipes[0]);
        stream_set_blocking($pipes[1], false);
        stream_set_blocking($pipes[2], false);

        $open = [1 => $pipes[1], 2 => $pipes[2]];
        $stdoutBuffer = '';
        $stderr = '';
        $events = [];
        $result = null;
        $failure = null;
        $deadline = $timeout !== null ? microtime(true) + $timeout : null;
        $timedOut = false;

        while (count($open) > 0) {
            if ($deadline !== null && microtime(true) >= $deadline) {
                $timedOut = true;
                break;
            }
            $read = array_values($open);
            $write = null;
            $except = null;
            $waitMicros = 200000;
            if ($deadline !== null) {
                $remaining = $deadline - microtime(true);
                if ($remaining <= 0) {
                    $timedOut = true;
                    break;
                }
                $waitMicros = (int) min($waitMicros, max(1000, $remaining * 1000000));
            }
            $ready = @stream_select($read, $write, $except, 0, $waitMicros);
            if ($ready === false) {
                break;
            }
            foreach ($read as $stream) {
                $index = null;
                foreach ($open as $key => $candidate) {
                    if ($candidate === $stream) {
                        $index = $key;
                        break;
                    }
                }
                if ($index === null) {
                    continue;
                }
                $chunk = fread($stream, 65536);
                if ($chunk === '' || $chunk === false) {
                    if (feof($stream)) {
                        fclose($stream);
                        unset($open[$index]);
                    }
                    continue;
                }
                if ($index === 2) {
                    $stderr .= $chunk;
                    continue;
                }
                $stdoutBuffer .= $chunk;
                while (($pos = strpos($stdoutBuffer, "\n")) !== false) {
                    $line = substr($stdoutBuffer, 0, $pos);
                    $stdoutBuffer = substr($stdoutBuffer, $pos + 1);
                    $line = trim($line);
                    if ($line === '') {
                        continue;
                    }
                    try {
                        $obj = json_decode($line, true, 512, JSON_THROW_ON_ERROR);
                    } catch (JsonException) {
                        continue;
                    }
                    if (!is_array($obj) || array_is_list($obj)) {
                        continue;
                    }
                    if ($onEvent !== null) {
                        try {
                            $onEvent($obj);
                        } catch (Throwable) {
                            // A host callback must not break event draining.
                        }
                    }
                    $type = $obj['type'] ?? null;
                    if ($type === 'result') {
                        if (isset($obj['data']) && is_array($obj['data']) && !array_is_list($obj['data'])) {
                            $result = $obj['data'];
                        }
                        $events[] = $obj;
                    } elseif ($type === 'error') {
                        $err = isset($obj['error']) && is_array($obj['error']) ? $obj['error'] : [];
                        $failure = [
                            is_string($err['code'] ?? null) ? $err['code'] : 'internal',
                            is_string($err['message'] ?? null) ? $err['message'] : 'updater error',
                        ];
                        $events[] = $obj;
                    } elseif ($type === null || $type === '') {
                        $result = $obj;
                        $events[] = $obj;
                    } else {
                        $events[] = $obj;
                    }
                }
            }
        }

        if ($timedOut) {
            foreach ($open as $stream) {
                @fclose($stream);
            }
            @proc_terminate($process, 9);
            @proc_close($process);
            throw new UpdateError(
                'cancelled',
                sprintf('updater timed out after %ss', $timeout),
                null,
                $events
            );
        }

        foreach ($open as $stream) {
            @fclose($stream);
        }
        $exitCode = proc_close($process);
        if ($stdoutBuffer !== '') {
            $line = trim($stdoutBuffer);
            if ($line !== '') {
                try {
                    $obj = json_decode($line, true, 512, JSON_THROW_ON_ERROR);
                    if (is_array($obj) && !array_is_list($obj)) {
                        if (($obj['type'] ?? null) === 'result' && is_array($obj['data'] ?? null)) {
                            $result = $obj['data'];
                        }
                        $events[] = $obj;
                    }
                } catch (JsonException) {
                    // ignore trailing partial line
                }
            }
        }

        if ($failure !== null || $exitCode !== 0) {
            $code = $failure[0] ?? self::exitCodeName($exitCode);
            $message = $failure[1] ?? null;
            if ($message === null || $message === '') {
                $trimmed = trim($stderr);
                $message = $trimmed !== '' ? $trimmed : "updater exited with code {$exitCode}";
            }
            throw new UpdateError($code, $message, $exitCode, $events);
        }

        return new Outcome($result, $events, $exitCode, $stderr);
    }
}
