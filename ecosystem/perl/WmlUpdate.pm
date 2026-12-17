package WmlUpdate;

# Zero-dependency Perl adapter for the WML Update sidecar NDJSON protocol.
#
# Uses only core modules (IPC::Open3, IO::Select, JSON::PP). Requires Perl 5.20+.

use strict;
use warnings;

use Carp qw(croak);
use IO::Select;
use IPC::Open3 qw(open3);
use JSON::PP qw(decode_json);
use Symbol qw(gensym);
use Time::HiRes qw(time);

our $VERSION = '0.1.0';

my %EXIT_CODES = (
    2   => 'config',
    3   => 'source',
    4   => 'integrity',
    5   => 'install',
    6   => 'locked',
    130 => 'cancelled',
);

sub exit_code_name {
    my ($code) = @_;
    return $EXIT_CODES{$code} // 'internal';
}

sub run {
    my (%opt) = @_;
    my $binary = $opt{binary};
    croak 'binary is required' unless defined $binary && length $binary;
    my $config  = $opt{config};
    my $command = $opt{command} // 'check';
    my $current = $opt{current_version};
    my $extra   = $opt{extra} // [];
    my $timeout = $opt{timeout};
    my $cancel  = $opt{cancel};
    my $on_event = $opt{on_event};
    my $env     = $opt{env} // {};

    if ($cancel && $cancel->()) {
        die WmlUpdate::Error->new(code => 'cancelled', message => 'cancelled by caller');
    }

    my @argv = ("$binary");
    if (defined $config) {
        push @argv, '--config', "$config";
    }
    push @argv, '--json', "$command";
    if (defined $current) {
        push @argv, '--current-version', "$current";
    }
    push @argv, map { "$_" } @$extra;

    local %ENV = %ENV;
    for my $key (keys %$env) {
        $ENV{$key} = "$env->{$key}";
    }

    my ($stdin, $stdout, $stderr);
    $stderr = gensym;
    my $pid = eval { open3($stdin, $stdout, $stderr, @argv) };
    if ($@) {
        (my $reason = $@) =~ s/\s+$//;
        die WmlUpdate::Error->new(code => 'config', message => "cannot start updater: $reason");
    }
    close $stdin;
    binmode $stdout;
    binmode $stderr;

    my $selector = IO::Select->new($stdout, $stderr);
    my %buffer = (fileno($stdout) => '', fileno($stderr) => '');
    my %open   = (fileno($stdout) => 1, fileno($stderr) => 1);
    my $stderr_text = '';
    my @events;
    my ($result, $failure, $timed_out);
    my $deadline = defined $timeout ? time() + $timeout : undef;

    my $finish_children = sub {
        for my $fh ($stdout, $stderr) {
            next unless defined $fh && defined fileno($fh);
            eval { close $fh };
        }
    };

    while (keys %open) {
        if ($cancel && $cancel->()) {
            kill 'KILL', $pid;
            waitpid($pid, 0);
            $finish_children->();
            die WmlUpdate::Error->new(code => 'cancelled', message => 'cancelled by caller', events => \@events);
        }
        my $wait = 0.1;
        if (defined $deadline) {
            my $remaining = $deadline - time();
            if ($remaining <= 0) {
                $timed_out = 1;
                last;
            }
            $wait = $remaining if $remaining < $wait;
        }
        my @ready = $selector->can_read($wait);
        for my $fh (@ready) {
            my $fno = fileno($fh);
            my $chunk = '';
            my $n = sysread($fh, $chunk, 65536);
            if (!defined $n || $n == 0) {
                delete $open{$fno};
                $selector->remove($fh);
                next;
            }
            if ($fh == $stdout) {
                $buffer{$fno} .= $chunk;
                while ($buffer{$fno} =~ s/^(.*?)\n//) {
                    my $line = $1;
                    $line =~ s/\r$//;
                    $line =~ s/^\s+|\s+$//g;
                    next unless length $line;
                    my $obj = eval { decode_json($line) };
                    next if $@ || ref($obj) ne 'HASH';
                    if ($on_event) {
                        eval { $on_event->($obj) };
                    }
                    my $type = defined $obj->{type} ? $obj->{type} : '';
                    if ($type eq 'result') {
                        $result = $obj->{data} if ref($obj->{data}) eq 'HASH';
                        push @events, $obj;
                    } elsif ($type eq 'error') {
                        my $err = ref($obj->{error}) eq 'HASH' ? $obj->{error} : {};
                        $failure = [
                            defined $err->{code} ? $err->{code} : 'internal',
                            defined $err->{message} ? $err->{message} : 'updater error',
                        ];
                        push @events, $obj;
                    } elsif (!defined $obj->{type} || $obj->{type} eq '') {
                        $result = $obj;
                        push @events, $obj;
                    } else {
                        push @events, $obj;
                    }
                }
            } else {
                $stderr_text .= $chunk;
            }
        }
    }

    if ($timed_out) {
        kill 'KILL', $pid;
        waitpid($pid, 0);
        $finish_children->();
        die WmlUpdate::Error->new(
            code     => 'cancelled',
            message  => "updater timed out after ${timeout}s",
            events   => \@events,
        );
    }

    waitpid($pid, 0);
    my $status = $?;
    $finish_children->();
    my $exit_code = $status >> 8;
    $exit_code = 1 if ($status & 127);
    $exit_code //= 0;

    if ($failure || $exit_code != 0) {
        my ($code, $message);
        if ($failure) {
            ($code, $message) = @$failure;
        } else {
            $code = exit_code_name($exit_code);
            (my $trimmed = $stderr_text) =~ s/^\s+|\s+$//g;
            $message = length $trimmed ? $trimmed : "updater exited with code $exit_code";
        }
        die WmlUpdate::Error->new(
            code      => $code,
            message   => $message,
            exit_code => $exit_code,
            events    => \@events,
        );
    }

    return {
        result    => $result,
        events    => \@events,
        exit_code => $exit_code,
        stderr    => $stderr_text,
        argv      => \@argv,
    };
}

package WmlUpdate::Error;

use strict;
use warnings;
use overload q{""} => sub { $_[0]->as_string }, fallback => 1;

sub new {
    my ($class, %args) = @_;
    return bless {
        code      => defined $args{code} ? "$args{code}" : 'internal',
        message   => defined $args{message} ? "$args{message}" : 'updater error',
        exit_code => $args{exit_code},
        events    => $args{events} // [],
    }, $class;
}

sub code      { $_[0]{code} }
sub message   { $_[0]{message} }
sub exit_code { $_[0]{exit_code} }
sub events    { $_[0]{events} }
sub as_string { 'updater error [' . $_[0]{code} . ']: ' . $_[0]{message} }

1;
