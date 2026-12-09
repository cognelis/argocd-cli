"""Run the built or installed CLI in disposable local profiles and Skill directories."""
import concurrent.futures
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
binary = os.path.abspath(sys.argv[1])
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("ARGOCD_", "XDG_", "CODEX_", "CLAUDE_"))}
    env.update(HOME=tmp, XDG_CONFIG_HOME=str(home/"xdg"), CODEX_HOME=str(home/"codex"),
               CLAUDE_CONFIG_DIR=str(home/"claude"), ZDOTDIR=tmp, TERM="xterm")
    # The candidate may have a temporary filename before promotion to dist/.
    (home/"argocd-cli").symlink_to(binary)
    env["PATH"] = tmp + os.pathsep + env["PATH"]

    def run(*args, check=True):
        r = subprocess.run([binary, *args], env=env, capture_output=True, text=True, timeout=20)
        if check and r.returncode:
            raise RuntimeError(f"{args}: {r.stderr}")
        return r

    def data(*args):
        return json.loads(run(*args).stdout)["data"]

    version = json.loads((ROOT/".codex-plugin/plugin.json").read_text())["version"]
    for flag in ("-v", "-V", "--version"):
        assert run(flag).stdout.strip() == version
    assert run("version").stdout.strip() == f"argocd-cli: {version}"
    assert run("version", "--short").stdout.strip() == version
    assert json.loads(run("version", "-o", "json").stdout) == {"argocd-cli": version}
    assert run("version", "-o", "yaml").stdout.strip() == f"argocd-cli: {version}"
    assert set(json.loads(run("--profile", "not-configured", "version", "--client", "-o", "json").stdout)) == {"client"}
    assert "Available Commands" in run().stdout
    assert run("profile", "import", check=False).returncode
    run("config", "set", "credential-store", "file", "--allow-plaintext")
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        list(pool.map(lambda p: run("profile", "add", p, "--url", f"https://{p}.invalid"), ("test", "prod")))
    assert data("profile","list")["current"] == ""
    assert data("config","path")["path"].endswith("config.json")
    assert len(data("profile")["profiles"]) == 2
    assert data("profile","show","prod")["server"] == "prod.invalid"
    run("config","set","default-profile","test")
    run("profile","use","prod")
    assert data("--profile","test","auth","status")["server"] == "test.invalid"
    assert "prod.invalid" not in run("--profile","test","context").stdout
    assert "prod.invalid" in run("context").stdout
    assert "prompts-enabled: true" in run("--profile", "test", "configure", "--prompts-enabled").stdout
    assert "prompts-enabled: false" in run("--profile", "prod", "configure").stdout
    assert "prompts-enabled: true" in run("--profile", "test", "configure").stdout
    assert "prompts-enabled: false" in run("--profile", "test", "configure", "--prompts-enabled=false").stdout

    assert run("--profile","typo","context",check=False).returncode
    for flags in (("--bad",), ("extra",), ("--output","bad"), ("--raw","--raw"), ("--out-file","")):
        r = run("profile","list",*flags,check=False)
        assert r.returncode == 2 and not r.stdout and json.loads(r.stderr)["error"]["code"] == "usage", flags
    assert run("auth","check","--timeout-seconds","0",check=False).returncode == 2
    unhealthy = run("doctor",check=False)
    assert unhealthy.returncode and not json.loads(unhealthy.stdout)["data"]["ok"]
    path = home/"export"/"inventory.json"
    assert run("--out-file",str(path),"profile","list","--raw").stdout == ""
    assert json.loads(path.read_text())["current"] == "prod"
    assert "prod.invalid" in run("profile","list","-o","text").stdout
    assert run("profile","list","--out-file",str(path),"-o","bad",check=False).returncode
    assert json.loads(path.read_text())["current"] == "prod"
    bad = home/"bad.json"
    bad.write_text("{")
    assert data("--config-file",str(bad),"profile","remove","prod","--dry-run")["executed"] is False
    assert data("profile","list")["current"] == "prod"

    guide = ROOT/"skills/argocd-cli"
    assert run("skills","show").stdout == (guide/"SKILL.md").read_text()
    run("skills","install","--target","both")
    state = data("skills","status")
    assert set(state["targets"].values()) == {"current"}
    for target in state["directories"].values():
        for source in guide.rglob("*"):
            if source.is_file():
                assert (Path(target)/source.relative_to(guide)).read_bytes() == source.read_bytes()
    codex, claude = (Path(state["directories"][name]) for name in ("codex","claude"))
    extra = codex/"mine.md"
    extra.write_text("keep")
    reference = codex/"references/profiles.md"
    reference.write_text("edited")
    (claude/"SKILL.md").unlink()
    (claude/"SKILL.md").symlink_to(extra)
    damaged = data("skills","status")
    assert damaged["targets"] == {"codex":"modified","claude":"symlink"}
    assert run("skills","install",check=False).returncode and reference.read_text() == "edited"
    (claude/"SKILL.md").unlink()
    assert data("skills","status")["targets"]["claude"] == "missing"
    run("skills","install")
    assert extra.read_text() == "keep"
    run("config","set","language","zh")
    assert run("skills","show").stdout == (guide/"SKILL.md").read_text()
    for shell in ("zsh","bash","powershell","elvish","fish"):
        p = home/("completion-"+shell)
        assert run("completion",shell,"--out-file",str(p)).stdout == ""
        assert "argocd-cli" in p.read_text()
    assert "列出已保存的 profile" in run("__complete","profile","").stdout
    assert "test" in run("__complete","--profile","te").stdout
    if shutil.which("expect") and shutil.which("zsh"):
        (home/"_argocd-cli").write_text((home/"completion-zsh").read_text())
        subprocess.run(["expect", str(ROOT/"test/completion.exp")], env=env, check=True, timeout=45)
    run("profile","remove","prod")
    assert data("profile","list")["current"] == ""
    assert not (home/"xdg"/"argocd"/"config").exists()
    print("Passed profile isolation, CLI output/errors, previews, Skill files and five shell generators")
