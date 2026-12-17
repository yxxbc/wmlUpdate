---
hide:
  - navigation
  - toc
  - footer
  - edit
  - view
title: Home
---

<div class="launch" markdown>
<div class="pitch" markdown>

# Ship updates on your terms.

WML Update checks, verifies and installs releases. You decide when to update, what to show and when to restart.

[Get started :material-arrow-right:](sdk.md){ .md-button .md-button--primary }
[Other languages](integration.md){ .md-button }

:material-microsoft-windows: Windows &emsp; :material-apple: macOS &emsp; :material-linux: Linux

</div>
<div class="console" markdown>

=== "Go SDK"

    ```go
    u, err := wmlupdate.New(wmlupdate.Options{
        ConfigPath: "updater.json",
        CurrentVersion: appVersion,
    })
    if err != nil { return err }
    defer u.Close()

    update, err := u.Check(ctx)
    if err != nil || !update.Available {
        return err
    }
    opts := wmlupdate.ApplyOptions{}
    _, err = u.Apply(ctx, update, opts)
    return err
    ```

=== "CLI"

    ```bash
    wml-update --config updater.json --json check

    wml-update --config updater.json --json update
    ```

=== "updater.json"

    ```json
    {
      "schema_version": 1,
      "app_id": "com.example.myapp",
      "current_version": "1.0.0",
      "source": {
        "type": "static",
        "manifest_url": "https://example.org/manifest.json"
      },
      "install": {
        "type": "directory",
        "path": "/opt/myapp"
      }
    }
    ```

</div>
</div>

<div class="install-line" markdown>

```bash
go get github.com/yxxbc/wmlUpdate@v1.3.0
```

</div>

<div class="route" markdown>

- :material-radar: **Check a release**

    Select a version and artifact from [GitHub Releases](github-releases.md) or a [static feed](self-hosting.md).

- :material-shield-check-outline: **Verify the bytes**

    Match the checked SHA-256 and [verify signatures](release-signing.md) before installing.

- :material-layers-triple-outline: **Apply safely**

    Stage file or directory swaps with [backups and recovery](architecture.md). Defer installation until exit on Windows.

</div>

<div class="ownership-link" markdown>

## Distributed by a package manager?

See which installations WML Update recognizes and how to leave updates to the package owner.

[Package manager compatibility :material-arrow-right:](package-managers.md)

</div>

## Release tooling

```bash
wml-update keygen --out-dir keys
wml-update publish --spec publish.json --out public/stable --key keys/signing-key.pem
```

Produces `manifest.json`, its Ed25519 signature, `checksums.txt` and a detached
checksum signature. See [self-hosting](self-hosting.md) and
[GitHub Releases](github-releases.md).

## Powered by WML Update

[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)

If your project uses WML Update, copy this Markdown into your README.
The badge is optional and its URL does not change with releases.

```markdown
[![Powered by WML Update](https://wml.yxxbc.bid/badge/powered-by.svg)](https://wml.yxxbc.bid/)
```
