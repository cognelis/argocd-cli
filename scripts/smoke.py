"""Run the built or installed CLI in disposable local profiles and Skill directories."""
import concurrent.futures
import json
import os
import pty
import select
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

    def terminal(*args):
        master, slave = pty.openpty()
        try:
            with os.fdopen(slave, "wb") as stdout, concurrent.futures.ThreadPoolExecutor(1) as pool:
                command = pool.submit(subprocess.run, [binary, *args], env=env, stdout=stdout,
                                      stderr=subprocess.PIPE, text=True, timeout=20)
                output = bytearray()
                # Drain concurrently and keep the slave open until all output is read on Darwin.
                while not command.done() or select.select([master], [], [], 0)[0]:
                    if select.select([master], [], [], 0.05)[0]:
                        output.extend(os.read(master, 4096))
                r = command.result()
            return r.returncode, output.decode().replace("\r\n", "\n"), r.stderr
        finally:
            os.close(master)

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
    inventory = run("profile", "list", "-o", "text").stdout
    assert "Current profile" in inventory and any("prod.invalid" in row and "missing" in row for row in inventory.splitlines())
    assert run("config", "show", "-o", "table").stdout == inventory
    diagnosis = run("doctor", "-o", "text", check=False)
    assert diagnosis.returncode and "failed" in diagnosis.stdout and "prod.invalid" in diagnosis.stdout
    assert "map[" not in diagnosis.stdout and diagnosis.stderr.startswith("Error: ")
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
    code, summary, stderr = terminal("skills", "status")
    count = len(state["files"]["codex"])
    assert code == 0 and not stderr and "Bundled version" in summary and version in summary
    assert summary.count(f"{count}/{count}") == 2 and "references/" not in summary and "map[" not in summary
    assert run("skills", "status", "-o", "table").stdout == summary
    assert run("skills", "install", "-o", "text").stdout == summary
    code, output, stderr = terminal("skills", "status", "-o", "text", "--json")
    assert not code and not stderr and json.loads(output)["data"] == state
    code, output, stderr = terminal("skills", "status", "--json", "--raw")
    assert not code and not stderr and json.loads(output) == state
    code, output, stderr = terminal("skills", "status", "--target", "invalid")
    assert code == 2 and not output and stderr.startswith("Error: ")
    assert run("skills", "status", "-o", "table", "--out-file", str(path)).stdout == ""
    assert path.read_text() == summary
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
    table = run("skills", "status", "-o", "text").stdout
    assert "codex modified references/profiles.md" in " ".join(table.split())
    assert "claude symlink SKILL.md" in " ".join(table.split())
    assert "references/triage.md" not in table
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
