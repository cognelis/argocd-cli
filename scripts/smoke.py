"""Exercise the built binary in an isolated home, without a cluster."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

binary = str(Path(sys.argv[1]).resolve())
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp)
    env = {k:v for k,v in os.environ.items() if not k.startswith(("ARGOCD_", "XDG_", "CODEX_", "CLAUDE_"))}
    env.update(HOME=tmp, XDG_CONFIG_HOME=str(home/"xdg"), CODEX_HOME=str(home/"codex"), CLAUDE_CONFIG_DIR=str(home/"claude"))
    def run(*args,check=True):
        return subprocess.run([binary,*args],check=check,env=env,capture_output=True,text=True,timeout=10)
    for flag in ("-v","-V","--version"):
        assert run(flag).stdout.strip()=="0.1.0"
    cfg = home/"official"
    cfg.write_text(json.dumps({
        "current-context":"prod",
        "contexts":[{"name":p,"server":p+".invalid","user":p} for p in ("test","prod")],
        "servers":[{"server":p+".invalid"} for p in ("test","prod")],
        "users":[{"name":p,"auth-token":p+"-example"} for p in ("test","prod")]
    }))
    cfg.chmod(0o600)
    original=cfg.read_bytes()
    for p in ("test","prod"):
        run("profile","import",p,"--context",p,"--config",str(cfg))
    run("profile","use","prod")
    info=json.loads(run("--profile","test","auth","status").stdout)["data"]
    assert info["server"]=="test.invalid"
    assert "test-example" not in json.dumps(info)
    assert "prod.invalid" not in run("--profile","test","context").stdout
    assert "prod.invalid" in run("context").stdout
    assert run("--profile","typo","context",check=False).returncode
    assert json.loads(run("profile","list").stdout)["data"]["current"]=="prod"
    run("skills","install","--target","both")
    assert set(json.loads(run("skills","status").stdout)["data"]["targets"].values())=={"current"}
    run("profile","remove","prod")
    assert json.loads(run("profile","list").stdout)["data"]["current"]==""
    assert cfg.read_bytes()==original
    print("Profile isolation, product version, errors, removal and Skill installation passed")
