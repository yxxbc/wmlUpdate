# WML Update manual

Add updates to a desktop app or command-line tool. The library handles release selection, verification and installation. Your application owns the schedule, consent and restart.

## 1. Connect your application

=== "Go SDK"

    Install the module, then follow the [Go SDK guide](sdk.md) to create an updater, check a release and apply its snapshot.

    ```sh
    go get github.com/yxxbc/wmlUpdate@v1.4.0
    ```

=== "CLI and other languages"

    [Download the CLI](https://github.com/yxxbc/wmlUpdate/releases) and use [JSON events or the local HTTP API](integration.md). After configuring the source, check without installing:

    ```sh
    wml-update --config updater.json --json check
    ```

## 2. Configure the update source

Choose [GitHub Releases](github-releases.md) or a [self-hosted manifest](self-hosting.md). Set the application ID, version, source and installation target in [updater.json](configuration.md#minimal-example).

## 3. Test an update

Check with a build older than your release. Verify the selected version and artifact, then apply to a disposable install directory. Use the [integration cookbook](cookbook.md) for user consent, shutdown and restart.

## Common tasks

- [Publish frequent updates](frequent-releases.md)
- [Understand verification and rollback safeguards](security.md)
- [Diagnose a failed update](troubleshooting.md)
- [Check package manager compatibility](package-managers.md)
- [Route updates through an external package-manager adapter](adapters.md)

## About WML

WML originated as the initials of Windows, macOS and Linux and is now an
independent open-source software brand focused on cross-platform maintenance
and update tooling. It is not limited to those platforms or to Go: WML Update
was born in Go and reaches other languages through its SDK, release CLI,
sidecar and adapters. WML Update is the current core product.

- [WML Identity design draft](https://github.com/yxxbc/wmlUpdate/blob/main/docs/identity.md) — repository design document, documentation only.
