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
        r = subprocess.run([binary, *args], env=env, capture_output=True, stdin=subprocess.DEVNULL, text=True, timeout=20)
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
    payload = {"version": version}
    envelope = {"schemaVersion": "1", "command": "version", "data": payload, "meta": {}}
    for flags in ((), ("--json",), ("--output=json",), ("--short", "-o", "json")):
        assert json.loads(run("version", *flags).stdout) == envelope
    for flags in (("--raw",), ("--output", "raw"), ("--raw", "--output", "table")):
        assert json.loads(run("version", *flags).stdout) == payload
    assert json.loads(run("--raw", "version").stdout) == payload
    assert terminal("version") == (0, f"argocd-cli: {version}\n", "")
    exported = home/"export"/"version.json"
    assert run("version", "--out-file", str(exported)).stdout == ""
    assert json.loads(exported.read_text()) == envelope

    def error(exit_code, category, *args):
        result = run(*args, check=False)
        assert result.returncode == exit_code and not result.stdout, (args, result)
        body = json.loads(result.stderr)
        assert body["schemaVersion"] == "1" and body["error"]["code"] == category and body["error"]["message"], (args, body)

    error(1, "command_failed", "version", "--out-file", str(exported.parent))
    for flags in (("--unknown",), ("extra",), ("--output", "bad"), ("--json", "--json")):
        error(2, "usage", "version", *flags)
    for args in (("--unknown",), ("no-such-action", "--output", "json"), ("help", "missing-topic"),
                 ("profile", "--raw", "--raw"), ("completion",), ("init",), ("auth", "set-token")):
        error(2, "usage", *args)
    bad_format = run("version", "--unknown", "--output", "table", check=False)
    assert bad_format.returncode == 2 and not bad_format.stdout and bad_format.stderr.startswith("Error: ")
    quoted_value = run("version", "--out-file", "--json", "extra", "-o", "text", check=False)
    assert quoted_value.returncode == 2 and not quoted_value.stdout and quoted_value.stderr.startswith("Error: ")
    error(2, "usage", "version", "--unknown", "-o", "--client")
    error(2, "usage", "version", "--unknown", "--", "--upstream")
    # The upstream version and other native commands keep their own exit status and stderr.
    for args in (("version", "--client", "--unknown"), ("version", "--unknown", "--client"),
                 ("version", "--unknown", "--client=false"), ("version", "--unknown", "--upstream"),
                 ("app", "list", "--unknown")):
        result = run(*args, check=False)
        assert result.returncode == 1 and not result.stdout and result.stderr.startswith("unknown flag:")
    assert set(json.loads(run("version", "-o", "wide", "-o", "json", "--client").stdout)) == {"client"}
    assert run("version", "--client", "--short").stdout == "argocd: v3.5.0\n"
    for args in (("auth", "status"), ("--json", "auth", "status"), ("auth", "login"), ("profile", "show", "absent"), ("config", "set", "default-profile", "absent")):
        error(3, "config", *args)
    for args in (("config", "show"), ("profile", "list")):
        assert data(*args)["current"] is None and data(*args)["profiles"] == []
    legacy = home/"legacy.json"
    legacy.write_text(json.dumps({"current": "", "profiles": {}}))
    assert data("--config-file", str(legacy), "profile", "list")["current"] is None
    assert run("version", "--short").stdout.strip() == version
    assert run("version", "-o", "yaml").stdout.strip() == f"argocd-cli: {version}"
    assert set(json.loads(run("--profile", "not-configured", "version", "--client", "-o", "json").stdout)) == {"client"}
    assert "Available Commands" in run().stdout
    assert run("profile", "import", check=False).returncode
    security_config = ["--config-file", str(home/"security.json")]
    choices = run("__complete", *security_config, "config", "set", "credential-store", "").stdout
    assert "keychain" in choices and "file" in choices
    if sys.platform == "darwin":
        assert "security" in choices
        for flags in ([], ["--migrate"]):
            receipt = data(*security_config, "config", "set", "credential-store", "security", *flags)
            assert receipt == {"credentialStore": "security", "migrated": 0}
        assert data(*security_config, "config", "show")["credentialStore"] == "security"
    else:
        assert "security" not in choices
        error(2, "usage", *security_config, "config", "set", "credential-store", "security")
        assert not (home/"security.json").exists()

    run("config", "set", "credential-store", "file", "--allow-plaintext")
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        list(pool.map(lambda p: run("profile", "add", p, "--url", f"https://{p}.invalid"), ("test", "prod")))
    assert data("profile","list")["current"] is None
    assert data("config","path")["path"].endswith("config.json")
    assert len(data("profile")["profiles"]) == 2
    assert data("profile","show","prod")["server"] == "prod.invalid"
    for command in (("profile", "use"), ("config", "use"), ("config", "set", "default-profile")):
        assert data(*command, "test")["current"] == "test"
        assert data(*command, "")["current"] is None
        assert data("profile", "list")["current"] is None
    assert run("profile", "use", "", "-o", "text").stdout.split() == ["Current", "-"]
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
    for flags in ((), ("--profile", "absent")):
        unhealthy = run(*flags, "doctor", "--no-update-check", check=False)
        report = json.loads(unhealthy.stdout)
        assert report["command"] == "doctor" and report["schemaVersion"] == "1"
        assert unhealthy.returncode == 3 and not report["data"]["ok"]
        assert json.loads(unhealthy.stderr)["error"]["code"] == "config"
        assert {c["name"]: c["status"] for c in report["data"]["checks"]} == {"package": "skipped", "local-config": "failed"}
    path = home/"export"/"inventory.json"
    assert run("--out-file",str(path),"profile","list","--raw").stdout == ""
    assert json.loads(path.read_text())["current"] == "prod"
    inventory = run("profile", "list", "-o", "text").stdout
    assert "Current profile" in inventory and any("prod.invalid" in row and "missing" in row for row in inventory.splitlines())
    assert run("config", "show", "-o", "table").stdout == inventory
    diagnosis = run("doctor", "--no-update-check", "-o", "text", check=False)
    assert diagnosis.returncode and "failed" in diagnosis.stdout and "prod.invalid" in diagnosis.stdout
    assert "map[" not in diagnosis.stdout and diagnosis.stderr.startswith("Error: ")
    assert run("profile","list","--out-file",str(path),"-o","bad",check=False).returncode
    assert json.loads(path.read_text())["current"] == "prod"
    registry = Path(data("config", "path")["path"])
    before = registry.read_bytes()
    alias = home/"registry-alias"
    alias.symlink_to(registry)
    error(2, "usage", "profile", "use", "test", "--out-file", str(registry))
    error(2, "usage", "version", "--out-file", str(alias))
    nested = home/"settings"/"sub"
    nested.mkdir(parents=True)
    (home/"jump").symlink_to(nested, target_is_directory=True)
    fresh = nested.parent/"fresh.json"
    error(2, "usage", "--config-file", str(fresh), "version", "--out-file", str(home/"jump"/".."/fresh.name))
    assert not fresh.exists()
    lock = Path(str(registry) + ".lock")
    inode = lock.stat().st_ino
    for target in (lock, Path(str(registry) + ".profiles")/"report"):
        error(2, "usage", "profile", "use", "test", "--out-file", str(target))
    error(1, "command_failed", "profile", "use", "test", "--out-file", str(path.parent))
    assert lock.stat().st_ino == inode
    assert registry.read_bytes() == before and alias.is_symlink()
    bad = home/"bad.json"
    bad.write_text("{")
    assert data("--config-file",str(bad),"profile","remove","prod","--dry-run")["executed"] is False
    assert data("profile","list")["current"] == "prod"

    invalid = home/"invalid-registry.json"
    alternate = ("--config-file", str(invalid))
    invalid.write_text(json.dumps({"current": "gone", "credentialStore": "bogus", "profiles": {}}))
    error(3, "config", *alternate, "config", "show")
    error(3, "config", *alternate, "profile", "add", "x", "--url", "https://x.invalid")
    run(*alternate, "config", "set", "credential-store", "file", "--allow-plaintext")
    error(3, "config", *alternate, "profile", "list")
    run(*alternate, "profile", "use", "")
    assert data(*alternate, "config", "show")["current"] is None
    invalid.write_text(json.dumps({"profiles": {"x": {"name": "x", "backend": "bogus", "id": "config"}}}))
    error(3, "config", *alternate, "profile", "list")
    error(3, "config", *alternate, "config", "set", "credential-store", "file", "--allow-plaintext", "--migrate")

    guide = ROOT/"skills/argocd-cli"
    assert run("skills","show").stdout == (guide/"SKILL.md").read_text()
    # An explicit non-default CODEX_HOME retains the isolated legacy behavior.
    targets = {r["target"]: Path(r["path"]) for r in data("skills", "targets")}
    assert targets["agents"] == targets["cursor"] == home/".agents/skills"
    assert targets["codex"] == home/"codex/skills"
    assert targets["claude"] == home/"claude/skills"
    assert targets["antigravity"] == home/".gemini/config/skills"
    assert targets["trae-cn"] == home/".trae-cn/skills"
    error(2, "usage", "skills", "migrate", "--dry-run")
    custom = home/"project space"/"my-skills"
    error(2, "usage", "skills", "install", "--target", "all", "--dir", str(custom))
    error(2, "usage", "skills", "install", "--dir", "")
    plan = json.loads(run("skills", "install", "--dir", str(custom), "--dry-run").stdout)
    assert plan["command"] == "skills.plan" and plan["data"][0]["status"] == "missing"
    checked = run("skills", "status", "--check", "--dir", str(custom), check=False)
    assert checked.returncode == 1 and not checked.stderr and json.loads(checked.stdout)["data"] == plan["data"]
    error(2, "usage", "skills", "install", "--dir", str(custom), "--out-file", str(custom/"argocd-cli/SKILL.md"))
    assert not custom.exists()
    assert data("skills", "install", "--dir", str(custom))[0]["agent"] == "custom"
    assert data("skills", "status", "--dir", str(custom))[0]["status"] == "current"
    assert data("skills", "status", "--dir", str(custom), "--check")[0]["status"] == "current"
    alias = home/"skill-alias"
    alias.symlink_to(custom)
    for action in (("status",), ("install", "--dry-run"), ("install",)):
        error(2, "usage", "skills", *action, "--dir", str(custom), "--out-file", str(alias/"argocd-cli/SKILL.md"))
    assert (custom/"argocd-cli/SKILL.md").read_bytes() == (guide/"SKILL.md").read_bytes()
    note = custom/"argocd-cli/references/triage.md"
    note.write_text("local")
    receipt = home/"skill-report.json"
    checked = run("skill", "status", "--dir", str(custom), "--check", "--out-file", str(receipt), check=False)
    assert checked.returncode == 1 and not checked.stdout and not checked.stderr
    assert json.loads(receipt.read_text())["data"][0]["changedFiles"] == ["references/triage.md"]
    error(2, "usage", "skills", "install", "--dir", str(custom), "--out-file", str(note))
    assert note.read_text() == "local"
    assert data("skills", "install", "--target", "gemini")[0]["status"] == "installed"
    assert data("skills", "status", "--target", "agents")[0]["status"] == "current"

    with tempfile.TemporaryDirectory() as clean:
        fresh = Path(clean)
        old_env = env.copy()
        env["HOME"] = clean
        env.pop("CODEX_HOME")
        env.pop("CLAUDE_CONFIG_DIR")
        old = fresh/".codex/skills/argocd-cli"
        shared = fresh/".agents/skills/argocd-cli"
        assert Path(data("skills", "status", "--target", "codex")[0]["path"]) == shared
        shutil.copytree(guide, old)
        assert Path(data("skills", "status", "--target", "codex")[0]["path"]) == old
        assert run("skills", "install", "--target", "agents", check=False).returncode
        error(2, "usage", "skills", "migrate", "--dry-run", "--out-file", str(old/"SKILL.md"))
        error(2, "usage", "skills", "migrate", "--out-file", str(shared/"SKILL.md"))
        assert data("skills", "migrate", "--dry-run")["status"] == "planned"
        assert not shared.parent.exists() and old.exists()
        note = old/"local.md"
        note.write_text("keep")
        assert run("skills", "migrate", check=False).returncode and note.read_text() == "keep"
        note.unlink()
        source = old/"SKILL.md"
        original = source.read_bytes()
        source.write_bytes(original + b"edited")
        assert run("skills", "migrate", check=False).returncode and not shared.exists()
        source.unlink()
        source.symlink_to(guide/"SKILL.md")
        assert run("skills", "migrate", check=False).returncode and source.is_symlink()
        source.unlink()
        assert run("skills", "migrate", check=False).returncode
        source.write_bytes(original)
        shared.mkdir(parents=True)
        assert run("skills", "migrate", check=False).returncode
        assert run("skills", "install", check=False).returncode and not (fresh/".claude").exists()
        assert {r["agent"] for r in data("skills", "status")} == {"codex", "agents", "claude"}
        shared.rmdir()
        result = data("skills", "migrate")
        assert result["status"] == "migrated" and not old.exists()
        assert (Path(result["backup"])/"SKILL.md").read_bytes() == original
        assert (shared/"SKILL.md").read_bytes() == original
        assert data("skills", "migrate")["status"] == "no-legacy"
        assert data("skills", "install", "--target", "codex")[0]["status"] == "unchanged"
        env = old_env

    missing = data("skills", "status", "--target", "codex")
    assert json.loads(run("--raw", "skills", "status", "--target", "codex").stdout) == missing
    assert len(missing) == 1 and missing[0]["installedVersion"] is None
    assert missing[0]["status"] == "missing" and "SKILL.md" in missing[0]["missingFiles"]
    assert Path(missing[0]["path"]) == home/"codex/skills/argocd-cli"
    assert not Path(missing[0]["path"]).exists()
    error(3, "config", "--config-file", str(bad), "config", "show")
    assert data("--config-file", str(bad), "version") == payload
    assert data("--config-file", str(bad), "skills", "status", "--target", "codex") == missing
    assert {r["status"] for r in data("skills","install","--target","both")} == {"installed"}
    state = data("skills","status")
    by_agent = {r["agent"]: r for r in state}
    assert set(by_agent) == {"codex", "claude"}
    for row in state:
        assert row["skill"] == "argocd-cli"
        assert row["status"] == "current" and row["installedVersion"] == row["bundledVersion"] == version
        assert row["changedFiles"] == row["missingFiles"] == row["unreadableFiles"] == []
        assert Path(row["filePath"]) == Path(row["path"])/"SKILL.md"
    code, summary, stderr = terminal("skills", "status")
    count = len(by_agent["codex"]["files"])
    assert code == 0 and not stderr and "Bundled version" in summary and version in summary
    assert summary.count(f"{count}/{count}") == 2 and "references/" not in summary and "map[" not in summary
    assert run("skills", "status", "-o", "table").stdout == summary
    assert {r["status"] for r in data("skills","install")} == {"unchanged"}
    code, output, stderr = terminal("skills", "status", "-o", "text", "--json")
    assert not code and not stderr and json.loads(output)["data"] == state
    code, output, stderr = terminal("skills", "status", "--json", "--raw")
    assert not code and not stderr and json.loads(output) == state
    code, output, stderr = terminal("skills", "status", "--target", "invalid")
    assert code == 2 and not output and stderr.startswith("Error: ")
    assert run("skills", "status", "-o", "table", "--out-file", str(path)).stdout == ""
    assert path.read_text() == summary
    for target in (r["path"] for r in state):
        for source in guide.rglob("*"):
            if source.is_file():
                assert (Path(target)/source.relative_to(guide)).read_bytes() == source.read_bytes()
    codex, claude = (Path(by_agent[name]["path"]) for name in ("codex","claude"))
    entry = codex/"SKILL.md"
    original = entry.read_text()
    entry.write_text(original.replace(f'version: "{version}"', 'version: "0.0.1"'))
    stale, = data("skills", "status", "--target", "codex")
    assert stale["installedVersion"] == "0.0.1" and stale["changedFiles"] == ["SKILL.md"]
    entry.write_text(original)
    auxiliary = codex/"references/profiles.md"
    auxiliary.unlink()
    partial, = data("skills", "status", "--target", "codex")
    assert partial["status"] == "different" and partial["missingFiles"] == ["references/profiles.md"]
    repaired, = data("skills", "install", "--target", "codex")
    assert repaired["status"] == "updated" and repaired["missingFiles"] == []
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
    damaged = {r["agent"]: r for r in damaged}
    assert damaged["codex"]["status"] == "different" and damaged["codex"]["changedFiles"] == ["references/profiles.md"]
    assert damaged["claude"]["status"] == "unreadable" and damaged["claude"]["unreadableFiles"] == ["SKILL.md"]
    assert run("skills","install",check=False).returncode and reference.read_text() == "edited"
    (claude/"SKILL.md").unlink()
    assert data("skills","status","--target","claude")[0]["status"] == "missing"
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
    assert data("profile","list")["current"] is None
    assert not (home/"xdg"/"argocd"/"config").exists()
    print("Passed public command regression: version, nullable profiles, exit codes, Skill status/install, offline doctor, previews and shell completions")
