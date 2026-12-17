"""Assemble the public site in a disposable Cloudflare staging directory."""
import html
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]

# v1.3.0 legacy manual: explicit allowlists so main's new docs/nav never leak in.
LEGACY_PAGES = (
    "sdk",
    "configuration",
    "integration",
    "cookbook",
    "security",
    "troubleshooting",
    "github-releases",
    "self-hosting",
    "manifest",
    "delta",
    "migration",
    "frequent-releases",
)
LEGACY_CURRENT_PAGES = ("index.md", "zh/index.md", "zh/start.md")
LEGACY_SKIPPED_LINE_PAGES = ("package-managers.md", "ecosystem.md", "identity.md")
LEGACY_NAV = """  - User manual: index.md
  - Get started:
      - Go SDK: sdk.md
      - Other languages: integration.md
      - Integration cookbook: cookbook.md
  - Reference:
      - Configuration: configuration.md
      - Go API ↗: https://pkg.go.dev/github.com/yxxbc/wmlUpdate
      - Troubleshooting: troubleshooting.md
  - Publishing:
      - GitHub Releases: github-releases.md
      - Self-hosting: self-hosting.md
      - Manifests: manifest.md
      - Frequent releases: frequent-releases.md
      - Optional delta updates: delta.md
  - Security: security.md
  - 中文指南:
      - 首页: zh/index.md
      - 快速接入: zh/start.md
      - 迁移指南: migration.md"""

# Repo-only material: must stay out of the online manual, search index and
# legacy archives. Prefixes are matched against the full MkDocs location.
ONLINE_EXCLUDED_PREFIXES = (
    "PROJECT",
    "adr",
    "architecture",
    "testing",
    "versioning",
    "roadmap",
    "release-signing",
    "documentation-split",
    "adapters/spark-research",
    "identity",
    "zh/identity",
    "zh/kit",
    "zh/showcase",
)

ONLINE_REQUIRED_ROUTES = (
    "",
    "sdk",
    "integration",
    "ecosystem",
    "cookbook",
    "showcase",
    "package-managers",
    "adapters",
    "configuration",
    "stability-lab",
    "troubleshooting",
    "github-releases",
    "self-hosting",
    "manifest",
    "frequent-releases",
    "delta",
    "security",
    "migration",
    "zh",
    "zh/start",
    "zh/ecosystem",
    "zh/package-managers",
    "zh/adapters",
)
LEGACY_REQUIRED_ROUTES = (
    "",
    "sdk",
    "integration",
    "cookbook",
    "configuration",
    "security",
    "migration",
    "zh",
    "zh/start",
)
# A published stable manual only contains routes that existed at release time;
# new guide pages may exist only in dev until the next release.
PUBLISHED_REQUIRED_ROUTES = LEGACY_REQUIRED_ROUTES
ONLINE_FORBIDDEN_ROUTES = (
    "zh/kit",
    "zh/showcase",
    "documentation-split",
    "adapters/spark-research",
    "identity",
    "zh/identity",
)
LEGACY_FORBIDDEN_ROUTES = (
    "zh/kit",
    "zh/showcase",
    "documentation-split",
    "adapters/spark-research",
    "identity",
    "zh/identity",
    "ecosystem",
    "zh/ecosystem",
    "showcase",
    "stability-lab",
    "package-managers",
    "zh/package-managers",
    "adapters",
    "zh/adapters",
)


def is_excluded_location(location):
    loc = str(location).lstrip("/")
    return any(loc == prefix or loc.startswith(prefix + "/") for prefix in ONLINE_EXCLUDED_PREFIXES)


def _strip_missing_md_links(docs):
    """Replace relative Markdown links whose target pages were not copied."""
    link_re = re.compile(r"\[([^\]]+)\]\(([^)]+)\)")

    for path in docs.rglob("*.md"):
        text = path.read_text()

        def replace(match):
            label, target = match.group(1), match.group(2)
            if target.startswith(("http://", "https://", "mailto:", "#")):
                return match.group(0)
            target_path = target.split("#", 1)[0]
            if not target_path or not target_path.endswith(".md"):
                return match.group(0)
            resolved = (path.parent / target_path).resolve()
            try:
                resolved.relative_to(docs.resolve())
            except ValueError:
                return label
            return match.group(0) if resolved.is_file() else label

        updated = link_re.sub(replace, text)
        if updated != text:
            path.write_text(updated)


def _legacy_config(main_config):
    pattern = re.compile(r"\nnav:\n.*?\n(?=extra:)", re.S)
    replacement = "\nnav:\n" + LEGACY_NAV + "\n"
    config, count = pattern.subn(lambda _: replacement, main_config, count=1)
    if count != 1:
        raise ValueError("Could not replace the nav block for the legacy manual")
    return config.replace(
        "site_url: https://wml.yxxbc.bid/",
        "site_url: https://wml.yxxbc.bid/latest/",
    )


def legacy_manual(output):
    # v1.3.0 predates the split. Use its API/config pages, not main's new
    # package ownership, ecosystem, showcase, identity or design pages. Leave
    # the numbered mike archive untouched.
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        docs = work / "docs"
        docs.mkdir()
        for folder in ("assets", "stylesheets", "javascripts"):
            shutil.copytree(ROOT / "docs" / folder, docs / folder)
        for name in LEGACY_PAGES:
            filename = f"docs/{name}.md"
            text = subprocess.check_output(
                ["git", "show", f"v1.3.0:{filename}"], cwd=ROOT, text=True
            )
            if name == "frequent-releases":
                text = (
                    text[: text.index("## This project")]
                    + text[text.index("## Publish a dedicated"):]
                )
            (work / filename).write_text(text)
        (docs / "zh").mkdir()
        for filename in LEGACY_CURRENT_PAGES:
            text = (ROOT / "docs" / filename).read_text()
            text = "\n".join(
                line
                for line in text.splitlines()
                if not any(token in line for token in LEGACY_SKIPPED_LINE_PAGES)
            )
            (docs / filename).write_text(text)

        _strip_missing_md_links(docs)
        for target in re.findall(r":\s*([^\s:]+\.md)\s*$", LEGACY_NAV, re.M):
            if not (docs / target).is_file():
                raise ValueError(f"Legacy nav target was not copied: {target}")

        config = _legacy_config((ROOT / "mkdocs.yml").read_text())
        (work / "mkdocs.yml").write_text(config)
        subprocess.run(["mkdocs", "build", "--strict"], cwd=work, check=True)

        legacy_index = json.loads((work / "site/search/search_index.json").read_text())
        leaked = [doc["location"] for doc in legacy_index["docs"] if is_excluded_location(doc["location"])]
        if leaked:
            raise ValueError(f"Excluded material in legacy search index: {leaked[:3]}")
        extra_pages = [
            route
            for route in LEGACY_FORBIDDEN_ROUTES
            if (work / "site" / route / "index.html").is_file()
        ]
        if extra_pages:
            raise ValueError(f"New pages leaked into legacy manual: {extra_pages}")

        if not output.is_symlink() or output.readlink() != Path("1.3.0"):
            raise ValueError("Expected mike's latest -> 1.3.0 alias")
        output.unlink()
        shutil.copytree(work / "site", output)


def _esc(value):
    return html.escape(str(value), quote=True)


def _observed_items(observed):
    labels = {
        "release": "release",
        "updated_version": "after update",
        "rolled_back_version": "after rollback",
        "backups": "retained backups",
        "v3_artifact_fetches": "3.0.0 downloads",
        "sse_events": "SSE events",
        "artifact_size": "artifact bytes",
        "artifact_name": "artifact",
        "artifact_sha256": "sha256",
        "job_id": "job",
    }
    items = []
    for key, value in observed.items():
        if value in (None, ""):
            continue
        if key == "artifact_sha256" and isinstance(value, str):
            value = value[:12] + "…"
        items.append(f"<span>{_esc(labels.get(key, key))}: {_esc(value)}</span>")
    return "".join(items)


def _showcase_claims(spec, ev, status):
    """Only verified scenarios may present verified claims as evidence."""
    if status == "verified":
        claims = ev.get("verified") or spec.get("proves") or []
        title = "Verified claims"
    elif status == "pending":
        claims = spec.get("proves") or []
        title = "Planned checks (not recorded)"
    else:
        claims = []
        title = ""
    if not claims:
        return ""
    items = "".join(f"<li>{_esc(item)}</li>" for item in claims)
    return f'<p class="claims-title">{_esc(title)}</p><ul>{items}</ul>'


def render_showcase(site):
    catalog = json.loads((ROOT / "showcase" / "catalog.json").read_text())
    results_path = ROOT / "showcase" / "results.json"
    results = json.loads(results_path.read_text()) if results_path.is_file() else {"scenarios": []}
    by_id = {}
    for entry in results.get("scenarios", []):
        sid = entry.get("id")
        if not sid or sid in by_id:
            raise ValueError(f"Invalid or duplicate result scenario id: {sid!r}")
        by_id[sid] = entry

    cards = []
    catalog_ids = set()
    for spec in catalog.get("scenarios", []):
        sid = spec.get("id", "")
        if not sid or sid in catalog_ids:
            raise ValueError(f"Invalid or duplicate catalog scenario id: {sid!r}")
        catalog_ids.add(sid)
        ev = by_id.get(sid, {})
        status = ev.get("status", "pending")
        if status not in ("verified", "failed", "skipped", "pending"):
            raise ValueError(f"Unexpected showcase status for {sid}: {status!r}")
        badge_label = status if status != "pending" else "not recorded"
        claims = _showcase_claims(spec, ev, status)
        output = ev.get("output") or []
        terminal = (
            "<pre class=\"terminal\">" + "\n".join(_esc(line) for line in output) + "</pre>"
            if output
            else "<pre class=\"terminal\">Run <code>go run ./cmd/wml-showcase</code> to record evidence.</pre>"
        )
        error = (
            f'<p class="summary error">{_esc(ev.get("error"))}</p>'
            if ev.get("error")
            else ""
        )
        observed = _observed_items(ev.get("observed") or {})
        duration = f" · {ev.get('duration_ms')}ms" if ev.get("duration_ms") is not None else ""
        cards.append(
            f"""<article class="card">
<div class="card-head"><h2>{_esc(spec.get('title', sid))}</h2>
<span class="badge {_esc(status)}">{_esc(badge_label)}{_esc(duration)}</span></div>
<div class="chips"><span class="chip">{_esc(spec.get('language', ''))}</span><span class="chip">{_esc(spec.get('surface', ''))}</span></div>
<p class="summary">{_esc(spec.get('summary', ''))}</p>
{error}
{claims}
{terminal}
<div class="observed">{observed}</div>
<p class="cmd">re-run: {_esc(spec.get('command', ''))}</p>
</article>"""
        )
    unknown_results = sorted(set(by_id) - catalog_ids)
    if unknown_results:
        raise ValueError(f"Results contain scenarios missing from catalog: {unknown_results}")

    platform = results.get("platform", "not recorded")
    generated = results.get("generated_at", "not recorded")
    counts = f"{results.get('passed', 0)} verified · {results.get('failed', 0)} failed · {results.get('skipped', 0)} skipped"
    page = f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="description" content="WML Showcase — reproducible integration runs recorded against a signed loopback update feed.">
<title>WML Showcase · WML Update</title>
<link rel="icon" href="/brand/favicon.png">
<link rel="stylesheet" href="/brand/showcase.css">
</head>
<body>
<header><nav class="wrap">
<a class="logo" href="/"><img src="/brand/logo.png" width="40" height="40" alt="">WML Update</a>
<a href="/">Home</a>
<a href="/latest/showcase/">Docs</a>
<a href="/latest/ecosystem/">Ecosystem</a>
<a href="https://github.com/yxxbc/wmlUpdate">GitHub ↗</a>
</nav></header>
<main class="wrap">
<section class="hero">
<p class="eyebrow">WML Showcase</p>
<h1>Verified integration runs, not screenshots.</h1>
<p class="lede">Every card below is executed by <code>go run ./cmd/wml-showcase</code> against a real loopback HTTP server, Ed25519-signed manifests and a throwaway install target. The evidence shown is the output recorded by the latest local run.</p>
<div class="meta"><span>last run: {_esc(generated)}</span><span>platform: {_esc(platform)}</span><span>{_esc(counts)}</span></div>
<div class="actions">
<a class="primary" href="/latest/showcase/">Read the guide →</a>
<a href="https://github.com/yxxbc/wmlUpdate/blob/main/showcase/catalog.json">Showcase catalog ↗</a>
</div>
</section>
<p class="notice">Evidence is recorded per platform. A single run is not a multi-platform certification; the <a href="/latest/stability-lab/">stability lab</a> covers crash and network fault matrices separately.</p>
<section class="cards">
{"".join(cards)}
</section>
</main>
<footer class="wrap"><span>WML Update · Apache-2.0</span>
<a href="/">Home</a>
<a href="/latest/showcase/">Docs</a>
<a href="/latest/stability-lab/">Stability lab</a>
<a href="https://github.com/yxxbc/wmlUpdate">GitHub ↗</a></footer>
</body>
</html>
"""
    out = site / "showcase" / "index.html"
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(page)


def validate_internal_links(site, page_path):
    """Check root-relative and relative references generated by the site pages."""
    text = page_path.read_text()
    refs = re.findall(r'(?:href|src|data-href)="([^"]+)"', text)
    site_root = site.resolve()
    for ref in refs:
        if ref.startswith(("http://", "https://", "mailto:", "#", "//", "data:")):
            continue
        path = urlsplit(ref).path
        if not path:
            continue
        if path.startswith("/"):
            rel = path.lstrip("/")
            if rel == "":
                target = site / "index.html"
            elif path.endswith("/"):
                target = site / rel / "index.html"
            else:
                target = site / rel
        else:
            target = (page_path.parent / path).resolve()
            try:
                target.relative_to(site_root)
            except ValueError:
                raise ValueError(f"Relative link escapes site root in {page_path}: {ref}") from None
        if not target.is_file():
            raise ValueError(
                f"Broken internal link in {page_path.relative_to(site)}: {ref} "
                f"(resolved to {target.relative_to(site)})"
            )


def _rewrite_unpublished_manual_links(site, page):
    """Point links to dev while a new guide has not reached the published release."""
    text = page.read_text()
    link_re = re.compile(r'((?:href|data-href)=")(/latest/[^"?#]*)([^"]*)(")')

    def exists(channel, rel):
        route = rel.strip("/")
        target = site / channel / route / "index.html" if route else site / channel / "index.html"
        return target.is_file()

    def replace(match):
        prefix, path, suffix, quote = match.groups()
        rel = path[len("/latest/"):]
        if not exists("latest", rel) and exists("dev", rel):
            path = "/dev/" + rel
        return prefix + path + suffix + quote

    updated = link_re.sub(replace, text)
    if updated != text:
        page.write_text(updated)


def assemble(site):
    versions = json.loads((site / "versions.json").read_text())
    version, = [v["version"] for v in versions if "latest" in v["aliases"]]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("Invalid stable version")
    legacy_latest = version == "1.3.0"
    if legacy_latest:
        legacy_manual(site / "latest")
    for channel in ("latest", "dev"):
        manual = site / channel
        legacy_channel = legacy_latest and channel == "latest"
        routes = LEGACY_REQUIRED_ROUTES if legacy_channel else (
            ONLINE_REQUIRED_ROUTES if channel == "dev" else PUBLISHED_REQUIRED_ROUTES
        )
        for route in routes:
            if not (manual / route / "index.html").is_file():
                raise ValueError(f"Missing {channel} manual page: {route}")
        for route in (LEGACY_FORBIDDEN_ROUTES if legacy_channel else ONLINE_FORBIDDEN_ROUTES):
            if (manual / route / "index.html").is_file():
                raise ValueError(f"Repository-only page published in {channel}: {route}")
        index = json.loads((manual / "search/search_index.json").read_text())
        leaked = [doc["location"] for doc in index["docs"] if is_excluded_location(doc["location"])]
        if leaked:
            raise ValueError(f"Project material in {channel} search index: {leaked[:3]}")
    # Preserve old inbound links without indexing contributor material.
    repo = "https://github.com/yxxbc/wmlUpdate/blob/main/docs"
    redirects = []
    for channel in ("dev", "latest"):
        for name in ("architecture", "testing", "versioning", "roadmap", "release-signing"):
            redirects.append(f"/{channel}/{name}/ {repo}/{name}.md 302")
        redirects.append(f"/{channel}/adr/ {repo}/adr/index.md 302")
        redirects.append(f"/{channel}/adr/:name/ {repo}/adr/:name.md 302")
    (site / "_redirects").write_text("\n".join(redirects) + "\n")
    brand = site / "brand"
    brand.mkdir()
    for name in ("logo.png", "favicon.png"):
        shutil.copyfile(ROOT / "docs/assets" / name, brand / name)
    for name in ("home.css", "home.js", "package.svg", "showcase.css"):
        shutil.copyfile(ROOT / "website" / name, brand / name)
    page = (ROOT / "website/index.html").read_text().replace("@VERSION@", version)
    (site / "index.html").write_text(page)
    render_showcase(site)
    homepage = site / "index.html"
    showcase_page = site / "showcase" / "index.html"
    _rewrite_unpublished_manual_links(site, homepage)
    _rewrite_unpublished_manual_links(site, showcase_page)
    validate_internal_links(site, homepage)
    validate_internal_links(site, showcase_page)


if __name__ == "__main__":
    assemble(Path(sys.argv[1]).resolve())
