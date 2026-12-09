import base64
import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import publish


class PublishTests(unittest.TestCase):
    def test_verify_all_then_resume_in_platform_order(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            files = [f"argocd-cli-0.1.0-{p}.tgz" for p in publish.PLATFORMS] + ["cognelis-argocd-cli-0.1.0.tgz"]
            sums = root / "SHA256SUMS"
            sums.write_text("".join(f"{hashlib.sha256(f.encode()).hexdigest()}  {f}\n" for f in files))
            for f in files:
                (root / f).write_text(f)
            (root / files[-1]).write_text("corrupt")
            with patch.object(publish, "urlopen") as lookup, patch.object(publish.subprocess, "run") as upload:
                with self.assertRaisesRegex(ValueError, "mismatch"):
                    publish.publish(root, "0.1.0")
                lookup.assert_not_called()
                (root / files[-1]).write_text(files[-1])
                integrity = "sha512-" + base64.b64encode(hashlib.sha512(files[0].encode()).digest()).decode()
                found = io.BytesIO(json.dumps({"dist": {"integrity": integrity}}).encode())
                lookup.side_effect = [found] + [HTTPError("", 404, "missing", {}, None)] * 4
                publish.publish(root, "0.1.0")
                self.assertEqual([Path(c.args[0][2]).name for c in upload.call_args_list], files[1:])
