#!/usr/bin/env python3
"""Fail if tracked Python imports a package outside the standard library.

The repository declares no Python dependencies, so its Python license surface
is empty and there is nothing for pip-licenses to inspect. This check keeps it
that way: a new third-party import fails CI until someone declares the
dependency in a requirements file and adds a pip-licenses step for it.

Archived evidence is exempt, because it is never edited and CI does not run it.
Pass the exempt path prefixes as arguments.
"""

import ast
import subprocess
import sys


def main(exempt):
    files = subprocess.run(["git", "ls-files", "*.py"], check=True, capture_output=True, text=True).stdout.split()
    local = {path.rsplit("/", 1)[-1][:-3] for path in files}
    allowed = set(sys.stdlib_module_names) | local | {"__future__"}
    found = []
    for path in files:
        if any(path.startswith(prefix) for prefix in exempt):
            continue
        with open(path, encoding="utf-8") as handle:
            tree = ast.parse(handle.read(), filename=path)
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                names = [alias.name for alias in node.names]
            elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
                names = [node.module]
            else:
                continue
            for name in names:
                top = name.split(".")[0]
                if top not in allowed:
                    found.append(f"{path}:{node.lineno}: {name}")
    if found:
        print("third-party Python imports found; declare them and add a pip-licenses check:")
        print("\n".join(found))
        return 1
    print(f"{len(files)} tracked Python files; only the standard library and local modules are imported outside {', '.join(exempt) or 'no exemptions'}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
