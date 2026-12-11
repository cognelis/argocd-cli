import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("build", ROOT / "scripts/build.py")
build = importlib.util.module_from_spec(spec)
spec.loader.exec_module(build)


class OfflineTests(unittest.TestCase):
    def test_ui_cache_reuses_only_completed_assets(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache = root / "cache/upstream.zip"
            sources = [root / name / "upstream" for name in ("cold", "warm", "repair")]
            for source in sources:
                (source / "ui").mkdir(parents=True)

            def compile_ui(*args, cwd, **kwargs):
                if args[0] == "pnpm":
                    app = cwd / "dist/app"
                    (app / "assets").mkdir(parents=True)
                    (app / "index.html").write_text("built")
                    (app / "assets/app.js").write_text("asset")

            with patch.object(build, "run", side_effect=compile_ui) as run:
                build.prepare_ui(sources[0], cache)
                self.assertEqual(run.call_count, 2)
                run.reset_mock()
                warm_app = sources[1] / "ui/dist/app"
                warm_app.mkdir(parents=True)
                (warm_app / "gitkeep").touch()
                build.prepare_ui(sources[1], cache)
                run.assert_not_called()
                self.assertFalse((warm_app / "gitkeep").exists())
                self.assertEqual((warm_app / "assets/app.js").read_text(), "asset")
                cache.write_bytes(b"incomplete")
                build.prepare_ui(sources[2], cache)
                self.assertEqual(run.call_count, 2)

    def test_distribution_uses_product_entrypoint(self):
        with tempfile.TemporaryDirectory() as tmp:
            build.prepare_integration(Path(tmp))
            source = Path(tmp) / "cmd/product-integration"
            self.assertEqual((source / "standalone.go").read_bytes(), (ROOT / "native/cli/standalone.go").read_bytes())
            self.assertTrue((source / "login_test.go").is_file())
            self.assertFalse((Path(tmp) / "cmd/argocd").exists())
        entry = (ROOT / "extension/engine/main.go").read_text()
        self.assertIn("commands.Run(os.Args[1:])", entry)
        self.assertNotIn("cmd/argocd/commands", entry)

    @unittest.skipUnless(shutil.which("argocd"), "optional upstream reference CLI")
    def test_reference_relogin_target(self):
        # Deliberately omit server records. Errors identify the target locally.
        contexts = [{"name":s,"server":s+".invalid","user":s} for s in ("test","prod")]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)/"config"
            def invoke(rows, active):
                path.write_text(json.dumps({"current-context":active,"contexts":rows}))
                os.chmod(path,0o600)
                env = {k:v for k,v in os.environ.items() if not k.startswith("ARGOCD_")}
                return subprocess.run(["argocd","--config",str(path),"--argocd-context","test","relogin"],
                                    capture_output=True,stdin=subprocess.DEVNULL,text=True,timeout=5,env=env)
            self.assertIn("prod.invalid",invoke(contexts,"prod").stderr)
            self.assertIn("test.invalid",invoke(contexts[:1],"test").stderr)

    def test_distribution_versions(self):
        manifests = [ROOT / d / "plugin.json" for d in (".codex-plugin",".claude-plugin")]
        self.assertTrue((ROOT / "LICENSE").read_text().startswith("MIT License\n"))
        notices = (ROOT / "THIRD_PARTY_NOTICES.md").read_text()
        self.assertIn("Copyright 2017-2018 The Argo Authors", notices)
        self.assertIn("END OF TERMS AND CONDITIONS", notices)
        for p in manifests:
            self.assertEqual(json.loads(p.read_text())["license"], "MIT")
        guide = (ROOT / "skills/argocd-cli/SKILL.md").read_text().split("---", 2)[1]
        self.assertIn("license: MIT", guide.splitlines())
        versions = [json.loads(p.read_text())["version"] for p in manifests]
        self.assertEqual(versions,[versions[0]]*2)
        self.assertIn(f'const productVersion = "{versions[0]}"',(ROOT/"native/cli/commands.go").read_text())
        self.assertIn(f'  version: "{versions[0]}"', (ROOT/"skills/argocd-cli/SKILL.md").read_text().split("---", 2)[1])
