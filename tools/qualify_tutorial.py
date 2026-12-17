#!/usr/bin/env python3
"""Follow docs/first-agent.md in a clean module outside the checkout.

The tutorial installs the release being prepared, `@VERSION` from
qualify_consumer.py. This script serves a disposable Git repository in which
that tag, and `main`, are the candidate commit, so the install resolves to
exactly that commit. It then runs the tutorial's commands as a new user
would: the setup block, main.go and main_test.go assembled from the tutorial's
Go blocks, the "Run it" block (whose output must equal the tutorial-output
block) and the test block. The repository's own tests run inside the module and
cannot see missing go.sum entries or other clean-module failures; this can.
"""
import argparse
import json
from pathlib import Path
import re
import tempfile

from qualify_consumer import DRIVER, MODULE, VERSION, command, download, environment, proxy_copy, require

DOC = "docs/first-agent.md"
EXAMPLE = "examples/first-agent"


def block(doc, marker, language):
    blocks = re.findall(r"<!-- " + marker + r" -->\n```" + language + r"\n(.*?)\n```", doc, flags=re.DOTALL)
    require(len(blocks) == 1, "expected one tutorial block for " + marker)
    return blocks[0]


def sources(repo, sha, doc):
    """Return main.go and main_test.go built only from the tutorial's Go blocks.

    The example's tutorial regions say which file a block belongs to;
    TestTutorialMatchesExample checks that the blocks equal those regions.
    """
    owner = {}
    for name in ("main.go", "main_test.go"):
        text = command(["git", "show", f"{sha}:{EXAMPLE}/{name}"], repo)
        for region in re.findall(r"// tutorial:begin (\w+)\n", text):
            owner[region] = name
    files = {"main.go": ["package main"], "main_test.go": ["package main"]}
    blocks = re.findall(r"<!-- tutorial:(\w+) -->\n```go\n(.*?)\n```", doc, flags=re.DOTALL)
    require(blocks, "no tutorial Go blocks")
    for name, body in blocks:
        require(name in owner, "tutorial block " + name + " has no region in the example")
        files[owner[name]].append(body)
    return {name: "\n\n".join(parts) + "\n" for name, parts in files.items()}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--candidate", metavar="COMMIT", required=True)
    p.add_argument("--output", type=Path)
    args = p.parse_args()
    repo = Path(command(["git", "rev-parse", "--show-toplevel"], Path.cwd())).resolve()
    sha = command(["git", "rev-parse", "--verify", args.candidate + "^{commit}"], repo)
    doc = command(["git", "show", f"{sha}:{DOC}"], repo) + "\n"
    with tempfile.TemporaryDirectory(prefix="alan-tutorial-") as tmp:
        work = Path(tmp).resolve()
        bare = work / "main.git"
        command(["git", "clone", "--quiet", "--bare", "--shared", "--no-tags", str(repo), str(bare)], work)
        command(["git", "update-ref", "refs/heads/main", sha], bare)
        command(["git", "update-ref", "refs/tags/" + VERSION, sha], bare)
        command(["git", "symbolic-ref", "HEAD", "refs/heads/main"], bare)
        # The SQLite driver comes from a local proxy holding the version the
        # candidate pins; the producer may use its ordinary module cache.
        mod = json.loads(command(["go", "mod", "edit", "-json"], repo))
        driver_version, = [r["Version"] for r in mod["Require"] if r["Path"] == DRIVER]
        proxy = work / "proxy"
        proxy_copy(download(DRIVER + "@" + driver_version, repo, None), proxy)
        env = environment(work / "consumer-cache", proxy.as_uri(), "off")
        env.update({
            "GOPRIVATE": MODULE,
            "GIT_ALLOW_PROTOCOL": "file",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_CONFIG_COUNT": "1",
            "GIT_CONFIG_KEY_0": "url." + bare.as_uri() + ".insteadOf",
            "GIT_CONFIG_VALUE_0": "https://" + MODULE,
        })
        home = work / "home"
        home.mkdir()
        command(["sh", "-eu", "-c", block(doc, "tutorial-setup", "sh")], home, env)
        apps = [d for d in home.iterdir() if (d / "go.mod").exists()]
        require(len(apps) == 1, "the setup block should create one module directory")
        app = apps[0]
        for name, text in sources(repo, sha, doc).items():
            (app / name).write_text(text)
        output = command(["sh", "-eu", "-c", block(doc, "tutorial-run", "sh")], app, env)
        expected = block(doc, "tutorial-output", "text").rstrip("\n")
        require(output == expected, "tutorial output differs:\n--- got\n" + output + "\n--- tutorial\n" + expected)
        ledger = (app / "agent.sqlite.refunds").read_text()
        require(ledger.count("\n") == 1, "refund ledger should hold one line: " + repr(ledger))
        tests = command(["sh", "-eu", "-c", block(doc, "tutorial-test", "sh")], app, env)
        config = json.loads(command(["go", "mod", "edit", "-json"], app, env))
        require(not config.get("Replace"), "the tutorial module should not need replacements")
        selected = json.loads(command(["go", "list", "-m", "-json", MODULE], app, env))
        require(selected["Version"] == VERSION, "the tutorial resolved " + selected["Version"] + ", not " + VERSION)
        require(selected.get("Origin", {}).get("Hash", sha) == sha, "the tutorial resolved another commit")
        command(["go", "mod", "verify"], app, env)
        result = {"commit": sha, "module_version": selected["Version"], "output": output.splitlines(),
                  "test": tests.splitlines(), "go_version": command(["go", "version"], app, env)}
    report = json.dumps(result, indent=2) + "\n"
    if args.output:
        args.output.write_text(report)
    print(report, end="")


if __name__ == "__main__":
    main()
