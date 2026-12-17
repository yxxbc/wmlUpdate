"""Regression tests for the public site assembler (no network required)."""
import importlib.util
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("assemble_site", ROOT / "scripts" / "assemble-site.py")
ASSEMBLE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ASSEMBLE)


class ExclusionTests(unittest.TestCase):
    def test_nested_prefixes_are_excluded(self):
        for location in ("zh/kit/", "zh/kit/#heading", "zh/showcase/", "identity/", "zh/identity/", "adr/0001/", "documentation-split/"):
            self.assertTrue(ASSEMBLE.is_excluded_location(location), location)
        for location in ("zh/ecosystem/", "showcase/", "sdk/", "zh/"):
            self.assertFalse(ASSEMBLE.is_excluded_location(location), location)

    def test_legacy_nav_is_explicit_and_safe(self):
        config = ASSEMBLE._legacy_config((ROOT / "mkdocs.yml").read_text())
        nav = config.split("nav:", 1)[1].split("extra:", 1)[0]
        for forbidden in ("zh/kit.md", "zh/showcase.md", "zh/identity.md", "identity.md",
                          "documentation-split.md", "ecosystem.md", "showcase.md",
                          "stability-lab.md", "package-managers.md"):
            self.assertNotIn(forbidden, nav)
        targets = re.findall(r":\s*([^\s:]+\.md)\s*$", ASSEMBLE.LEGACY_NAV, re.M)
        self.assertIn("sdk.md", targets)
        self.assertIn("zh/start.md", targets)
        for target in targets:
            self.assertTrue((ROOT / "docs" / target).is_file(), target)


class RenderingTests(unittest.TestCase):
    def test_showcase_claims_only_for_verified(self):
        spec = {"proves": ["planned claim"]}
        verified = ASSEMBLE._showcase_claims(spec, {"verified": ["real claim"]}, "verified")
        self.assertIn("real claim", verified)
        self.assertNotIn("planned claim", verified)
        failed = ASSEMBLE._showcase_claims(spec, {"verified": []}, "failed")
        self.assertEqual(failed, "")
        pending = ASSEMBLE._showcase_claims(spec, {}, "pending")
        self.assertIn("planned claim", pending)
        self.assertIn("not recorded", pending)

    def test_observed_keeps_unknown_keys(self):
        rendered = ASSEMBLE._observed_items({"release": "2.0.0", "future_metric": 12, "empty": ""})
        self.assertIn("future_metric: 12", rendered)
        self.assertNotIn("empty", rendered)
        self.assertIn("release: 2.0.0", rendered)

    def test_internal_link_validation(self):
        with tempfile.TemporaryDirectory() as tmp:
            site = Path(tmp)
            (site / "latest" / "zh").mkdir(parents=True)
            (site / "latest" / "zh" / "index.html").write_text("ok")
            (site / "brand").mkdir()
            (site / "brand" / "a.css").write_text("ok")
            page = site / "index.html"
            page.write_text('<a href="/latest/zh/" data-href="/latest/zh/">ok</a><link href="/brand/a.css"><img src="/brand/a.css">')
            ASSEMBLE.validate_internal_links(site, page)
            page.write_text('<a href="/latest/zh/missing/">bad</a>')
            with self.assertRaises(ValueError):
                ASSEMBLE.validate_internal_links(site, page)

    def test_missing_links_are_stripped_in_legacy_docs(self):
        with tempfile.TemporaryDirectory() as tmp:
            docs = Path(tmp)
            (docs / "zh").mkdir()
            (docs / "sdk.md").write_text("# SDK\n")
            page = docs / "zh" / "index.md"
            page.write_text("[SDK](../sdk.md) [Missing](kit.md#x) [External](https://example.test/x.md)")
            ASSEMBLE._strip_missing_md_links(docs)
            text = page.read_text()
            self.assertIn("[SDK](../sdk.md)", text)
            self.assertNotIn("kit.md", text)
            self.assertIn("Missing", text)
            self.assertIn("https://example.test/x.md", text)


class AssemblyTests(unittest.TestCase):
    def test_assemble_rejects_excluded_search_material(self):
        with tempfile.TemporaryDirectory() as tmp:
            site = Path(tmp)
            (site / "versions.json").write_text(json.dumps([{"version": "1.4.0", "aliases": ["latest"]}]))
            for channel in ("latest", "dev"):
                for route in ASSEMBLE.ONLINE_REQUIRED_ROUTES:
                    d = site / channel / route
                    d.mkdir(parents=True, exist_ok=True)
                    (d / "index.html").write_text("x")
                (site / channel / "search").mkdir(exist_ok=True)
                (site / channel / "search" / "search_index.json").write_text(
                    json.dumps({"docs": [{"location": "sdk/"}, {"location": "zh/kit/"}]})
                )
            with self.assertRaises(ValueError):
                ASSEMBLE.assemble(site)

    def test_published_latest_may_lack_new_dev_pages(self):
        with tempfile.TemporaryDirectory() as tmp:
            site = Path(tmp)
            (site / "versions.json").write_text(json.dumps([{"version": "1.4.0", "aliases": ["latest"]}]))
            for channel, routes in (
                ("latest", ASSEMBLE.PUBLISHED_REQUIRED_ROUTES),
                ("dev", ASSEMBLE.ONLINE_REQUIRED_ROUTES),
            ):
                for route in routes:
                    d = site / channel / route
                    d.mkdir(parents=True, exist_ok=True)
                    (d / "index.html").write_text("x")
                (site / channel / "search").mkdir(exist_ok=True)
                (site / channel / "search" / "search_index.json").write_text(
                    json.dumps({"docs": [{"location": "sdk/"}]})
                )
            ASSEMBLE.assemble(site)
            homepage = (site / "index.html").read_text()
            self.assertIn("/dev/zh/ecosystem/", homepage)
            self.assertIn("/dev/ecosystem/", homepage)
            self.assertNotIn("/latest/zh/ecosystem/", homepage)
            showcase = (site / "showcase" / "index.html").read_text()
            self.assertIn("/dev/ecosystem/", showcase)
            self.assertIn("/dev/stability-lab/", showcase)

    def test_dev_missing_new_page_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            site = Path(tmp)
            (site / "versions.json").write_text(json.dumps([{"version": "1.4.0", "aliases": ["latest"]}]))
            for channel in ("latest", "dev"):
                routes = ASSEMBLE.PUBLISHED_REQUIRED_ROUTES if channel == "latest" else ASSEMBLE.ONLINE_REQUIRED_ROUTES
                for route in routes:
                    if channel == "dev" and route == "ecosystem":
                        continue
                    d = site / channel / route
                    d.mkdir(parents=True, exist_ok=True)
                    (d / "index.html").write_text("x")
                (site / channel / "search").mkdir(exist_ok=True)
                (site / channel / "search" / "search_index.json").write_text(json.dumps({"docs": []}))
            with self.assertRaisesRegex(ValueError, "Missing dev manual page: ecosystem"):
                ASSEMBLE.assemble(site)

    def test_assemble_synthetic_site(self):
        with tempfile.TemporaryDirectory() as tmp:
            site = Path(tmp)
            (site / "versions.json").write_text(json.dumps([{"version": "1.4.0", "aliases": ["latest"]}]))
            for channel in ("latest", "dev"):
                for route in ASSEMBLE.ONLINE_REQUIRED_ROUTES:
                    d = site / channel / route
                    d.mkdir(parents=True, exist_ok=True)
                    (d / "index.html").write_text("x")
                (site / channel / "search").mkdir(exist_ok=True)
                (site / channel / "search" / "search_index.json").write_text(
                    json.dumps({"docs": [{"location": ""}, {"location": "sdk/"}, {"location": "zh/ecosystem/"}]})
                )
            ASSEMBLE.assemble(site)
            self.assertTrue((site / "index.html").is_file())
            page = (site / "showcase" / "index.html").read_text()
            self.assertIn("Verified claims", page)
            self.assertIn("/latest/ecosystem/", page)
            self.assertNotIn("/latest/zh/ecosystem/", page)
            self.assertNotIn('href="/latest/zh/ecosystem/"', page)

    @unittest.skipUnless(shutil.which("mkdocs"), "mkdocs is not installed")
    @unittest.skipUnless(
        subprocess.run(
            ["git", "show", "v1.3.0:docs/sdk.md"],
            cwd=ROOT,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        ).returncode == 0,
        "v1.3.0 tag is not available in this checkout",
    )
    def test_legacy_manual_builds_without_new_pages(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "latest"
            out.symlink_to("1.3.0")
            ASSEMBLE.legacy_manual(out)
            index = json.loads((out / "search" / "search_index.json").read_text())
            self.assertEqual([], [d["location"] for d in index["docs"] if ASSEMBLE.is_excluded_location(d["location"])])
            for route in ("zh/kit", "zh/showcase", "ecosystem", "zh/ecosystem", "showcase",
                          "stability-lab", "identity", "zh/identity", "documentation-split"):
                self.assertFalse((out / route / "index.html").exists(), route)


if __name__ == "__main__":
    unittest.main()
