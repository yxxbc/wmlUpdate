#!/usr/bin/env perl
use strict;
use warnings;

use Config;
use File::Spec;
use File::Temp qw(tempdir);
use FindBin;
use IO::Socket::INET;
use JSON::PP qw(encode_json);
use POSIX ();

use lib $FindBin::Bin;
use WmlUpdate;

my $BIN = $ENV{WML_UPDATE_BIN};
die "set WML_UPDATE_BIN to a wml-update binary\n" unless defined $BIN && length $BIN;

my $ARTIFACT = "file 2.0.0\n";
my $GOOD_SHA = '6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7';
my $ZERO_SHA = '0' x 64;

sub assert_ok {
    my ($condition, $message) = @_;
    die "ASSERT FAILED: $message\n" unless $condition;
}

sub platform_names {
    my @uname = POSIX::uname();
    my $machine = $uname[4] // '';
    my $os = $^O =~ /darwin/i ? 'darwin'
           : $^O =~ /MSWin/i  ? 'windows'
           : 'linux';
    my $arch = $machine =~ /arm64|aarch64/i ? 'arm64' : 'amd64';
    return ($os, $arch);
}

sub manifest {
    my ($sha) = @_;
    my ($os, $arch) = platform_names();
    return encode_json({
        schema_version => 1,
        app_id         => 'com.wml.perl.test',
        channel        => 'stable',
        version        => '2.0.0',
        notes          => 'perl fixture',
        assets         => [{
            name   => 'app-2.0.0.bin',
            os     => $os,
            arch   => $arch,
            url    => 'app-2.0.0.bin',
            sha256 => $sha,
            size   => length($ARTIFACT),
            format => 'raw',
        }],
    });
}

sub start_feed {
    my ($sha) = @_;
    my $listener = IO::Socket::INET->new(
        LocalAddr => '127.0.0.1',
        LocalPort => 0,
        Listen    => 5,
        ReuseAddr => 1,
        Proto     => 'tcp',
    ) or die "bind mock feed: $!\n";
    my $port = $listener->sockport;
    my $manifest = manifest($sha);
    my $pid = fork();
    die "fork failed: $!\n" unless defined $pid;
    if ($pid == 0) {
        while (my $client = $listener->accept) {
            my $request = <$client> // '';
            while (my $header = <$client>) {
                last if $header eq "\r\n" || $header eq "\n";
            }
            my $path = (split / /, $request)[1] // '/';
            my ($status, $body, $type) =
                $path eq '/manifest.json' ? ('200 OK', $manifest, 'application/json')
              : $path eq '/app-2.0.0.bin' ? ('200 OK', $ARTIFACT, 'application/octet-stream')
              : ('404 Not Found', 'not found', 'text/plain');
            print {$client}
                "HTTP/1.1 $status\r\nContent-Type: $type\r\nContent-Length: "
                . length($body) . "\r\nConnection: close\r\n\r\n$body";
            close $client;
        }
        exit 0;
    }
    close $listener;
    return ($pid, $port);
}

sub fixture {
    my ($tag, $sha) = @_;
    my $dir = tempdir("wml-perl-$tag-XXXXXX", DIR => File::Spec->tmpdir(), CLEANUP => 1);
    my ($server_pid, $port) = start_feed($sha);
    my $target = File::Spec->catfile($dir, 'app.bin');
    my $state  = File::Spec->catfile($dir, 'state');
    open my $fh, '>', $target or die "write target: $!";
    print {$fh} "file 1.0.0\n";
    close $fh;
    my ($os, $arch) = platform_names();
    my $config = File::Spec->catfile($dir, 'updater.json');
    open my $cfg, '>', $config or die "write config: $!";
    print {$cfg} encode_json({
        schema_version  => 1,
        app_id          => 'com.wml.perl.test',
        channel         => 'stable',
        current_version => '1.0.0',
        source          => {
            type         => 'static',
            manifest_url => "http://127.0.0.1:$port/manifest.json",
        },
        asset_rules => [{
            os     => $os,
            arch   => $arch,
            match  => 'app-*.bin',
            format => 'raw',
        }],
        install => {
            type         => 'file',
            path         => $target,
            keep_backups => 1,
        },
        state_dir => $state,
        download  => {
            timeout       => '20s',
            retries       => 1,
            stall_timeout => '4s',
        },
    });
    close $cfg;
    return {
        dir       => $dir,
        config    => $config,
        target    => $target,
        server_pid => $server_pid,
    };
}

sub stop_fixture {
    my ($fx) = @_;
    if ($fx->{server_pid}) {
        kill 'TERM', $fx->{server_pid};
        waitpid($fx->{server_pid}, 0);
    }
}

sub test_ndjson_check_update_recheck {
    my $fx = fixture('happy', $GOOD_SHA);
    eval {
        my @seen;
        my $check = WmlUpdate::run(
            binary          => $BIN,
            config          => $fx->{config},
            command         => 'check',
            current_version => '1.0.0',
            on_event        => sub { push @seen, $_[0] },
        );
        assert_ok($check->{result}{status} eq 'update_available', 'check status');
        assert_ok($check->{result}{latest_version} eq '2.0.0', 'latest version');
        assert_ok(scalar(@seen) > 0, 'missing events');

        my $update = WmlUpdate::run(
            binary          => $BIN,
            config          => $fx->{config},
            command         => 'update',
            current_version => '1.0.0',
        );
        assert_ok($update->{result}{status} eq 'updated', 'update status');
        open my $fh, '<', $fx->{target} or die "read target: $!";
        local $/;
        my $content = <$fh>;
        close $fh;
        assert_ok($content eq $ARTIFACT, "installed content: '$content'");

        my $again = WmlUpdate::run(
            binary          => $BIN,
            config          => $fx->{config},
            command         => 'check',
            current_version => '2.0.0',
        );
        assert_ok($again->{result}{status} eq 'up_to_date', 'recheck status');
    };
    my $err = $@;
    stop_fixture($fx);
    die $err if $err;
}

sub test_integrity_error_is_typed {
    my $fx = fixture('integrity', $ZERO_SHA);
    eval {
        my $error;
        eval {
            WmlUpdate::run(
                binary          => $BIN,
                config          => $fx->{config},
                command         => 'update',
                current_version => '1.0.0',
            );
        };
        $error = $@;
        assert_ok(ref($error) eq 'WmlUpdate::Error', 'expected WmlUpdate::Error');
        assert_ok($error->code eq 'integrity', 'error code');
        assert_ok($error->exit_code == 4, 'exit code');
        open my $fh, '<', $fx->{target} or die "read target: $!";
        local $/;
        my $content = <$fh>;
        close $fh;
        assert_ok($content eq "file 1.0.0\n", 'target changed after integrity error');
    };
    my $err = $@;
    stop_fixture($fx);
    die $err if $err;
}

sub test_pre_cancelled_run {
    my $error;
    eval {
        WmlUpdate::run(
            binary => File::Spec->catfile($FindBin::Bin, 'missing-binary'),
            config => 'missing.json',
            cancel => sub { 1 },
        );
    };
    $error = $@;
    assert_ok(ref($error) eq 'WmlUpdate::Error', 'expected WmlUpdate::Error');
    assert_ok($error->code eq 'cancelled', 'cancel code');
}

unless (caller) {
    test_ndjson_check_update_recheck();
    test_integrity_error_is_typed();
    test_pre_cancelled_run();
    print "perl adapter tests: 3 passed\n";
}
