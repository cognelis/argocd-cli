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
    def test_publish_only_the_verified_launcher(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            launcher = root / "cognelis-argocd-cli-0.1.1.tgz"
            (root / "SHA256SUMS").write_text(f"{hashlib.sha256(b'launcher').hexdigest()}  {launcher.name}\n")
            with patch.object(publish, "urlopen") as lookup, patch.object(publish.subprocess, "run") as upload:
                launcher.write_bytes(b"corrupt")
                with self.assertRaisesRegex(ValueError, "mismatch"):
                    publish.publish(root, "0.1.1")
                lookup.assert_not_called()
                launcher.write_bytes(b"launcher")
                integrity = "sha512-" + base64.b64encode(hashlib.sha512(b"launcher").digest()).decode()
                lookup.return_value = io.BytesIO(json.dumps({"dist": {"integrity": integrity}}).encode())
                publish.publish(root, "0.1.1")
                upload.assert_not_called()
                lookup.side_effect = HTTPError("", 404, "missing", {}, None)
                publish.publish(root, "0.1.1")
                self.assertEqual(Path(upload.call_args.args[0][2]), launcher.resolve())
