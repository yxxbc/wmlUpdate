"""Assemble the public site in a disposable Cloudflare staging directory."""
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def legacy_manual(output):
    # v1.3.0 predates the split. Use its API/config pages, not main's new
    # package ownership feature. Leave the numbered mike archive untouched.
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        docs = work / "docs"
        docs.mkdir()
        for folder in ("assets", "stylesheets", "javascripts"):
            shutil.copytree(ROOT / "docs" / folder, docs / folder)
        for name in ("sdk", "configuration", "integration", "cookbook", "security",
                     "troubleshooting", "github-releases", "self-hosting", "manifest",
                     "delta", "migration", "frequent-releases"):
            filename = f"docs/{name}.md"
            text = subprocess.check_output(
                ["git", "show", f"v1.3.0:{filename}"], cwd=ROOT, text=True)
            if name == "frequent-releases":
                text = text[:text.index("## This project")] + text[text.index("## Publish a dedicated"):]
            (work / filename).write_text(text)
        (docs / "zh").mkdir()
        for filename in ("index.md", "zh/index.md", "zh/start.md"):
            text = (ROOT / "docs" / filename).read_text()
            text = "\n".join(line for line in text.splitlines() if "package-managers.md" not in line)
            (docs / filename).write_text(text)
        config = (ROOT / "mkdocs.yml").read_text()
        config = "\n".join(line for line in config.splitlines() if "package-managers.md" not in line)
        config = config.replace("site_url: https://wml.yxxbc.bid/", "site_url: https://wml.yxxbc.bid/latest/")
        (work / "mkdocs.yml").write_text(config)
        subprocess.run(["mkdocs", "build", "--strict"], cwd=work, check=True)
        if not output.is_symlink() or output.readlink() != Path("1.3.0"):
            raise ValueError("Expected mike's latest -> 1.3.0 alias")
        output.unlink()
        shutil.copytree(work / "site", output)


def assemble(site):
    versions = json.loads((site / "versions.json").read_text())
    version, = [v["version"] for v in versions if "latest" in v["aliases"]]
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("Invalid stable version")
    if version == "1.3.0":
        legacy_manual(site / "latest")
    for channel in ("latest", "dev"):
        manual = site / channel
        for route in ("", "sdk", "zh", "zh/start", "integration"):
            if not (manual / route / "index.html").is_file():
                raise ValueError(f"Missing {channel} manual page: {route}")
        index = json.loads((manual / "search/search_index.json").read_text())
        excluded = {"architecture", "adr", "testing", "roadmap", "versioning", "PROJECT", "release-signing"}
        if any(doc["location"].split("/")[0] in excluded for doc in index["docs"]):
            raise ValueError(f"Project material in {channel} search index")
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
    for name in ("home.css", "home.js", "package.svg"):
        shutil.copyfile(ROOT / "website" / name, brand / name)
    page = (ROOT / "website/index.html").read_text().replace("@VERSION@", version)
    (site / "index.html").write_text(page)


if __name__ == "__main__":
    assemble(Path(sys.argv[1]).resolve())
