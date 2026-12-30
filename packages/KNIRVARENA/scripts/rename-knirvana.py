#!/usr/bin/env python3
"""Rename KNIRVANA to KNIRVARENA in every git-tracked file of this repository.

Dry run by default; pass --apply to change files. --diff shows every changed line.
Safe to run again: a renamed file has nothing left to match.
"""
import re
import subprocess
import sys
from pathlib import Path

# KNIRVARENA holds a stale nested .git, so always use the parent repository.
ROOT = Path(__file__).resolve().parents[3]
SELF = Path(__file__).resolve().relative_to(ROOT).as_posix()

# Generated or tool-owned folders, skipped at any depth.
SKIP = re.compile(r"(^|/)(dist[^/]*|node_modules|test-results|coverage|\.entire|\.ua)/")
CASES = {"KNIRVANA": "KNIRVARENA", "Knirvana": "Knirvarena", "knirvana": "knirvarena"}
# KNIRVANALYTICS is KNIRV analytics, not the game.
WORD = re.compile("(?:" + "|".join(CASES) + ")(?!(?i:lytics))")


def git(*args):
    return subprocess.run(["git", "-C", str(ROOT), *args], check=True,
                          capture_output=True, text=True).stdout


def rename(text):
    return WORD.sub(lambda m: CASES[m[0]], text)


def plan():
    edits, moves = {}, {}
    for path in git("ls-files", "-z").split("\0"):
        if not path or path == SELF or SKIP.search(path):
            continue
        file = ROOT / path
        if not file.is_file() or file.is_symlink():
            continue
        target = rename(path)
        if target != path:
            moves[path] = target
        try:
            old = file.read_bytes().decode("utf-8")
        except UnicodeDecodeError:
            continue
        new = rename(old)
        if new != old:
            edits[path] = (old, new)
    return edits, moves


def main():
    args = set(sys.argv[1:])
    if args - {"--apply", "--diff"}:
        sys.exit("usage: rename-knirvana.py [--diff] [--apply]")
    edits, moves = plan()

    total = 0
    for path, (old, new) in edits.items():
        changed = [(n, a, b) for n, (a, b) in
                   enumerate(zip(old.split("\n"), new.split("\n")), 1) if a != b]
        total += len(changed)
        print(f"edit   {path}  ({len(changed)} lines)")
        if "--diff" in args:
            for n, a, b in changed:
                print(f"  {n}- {a.strip()[:160]}\n  {n}+ {b.strip()[:160]}")
    for src, dst in moves.items():
        print(f"rename {src}\n    -> {dst}")
    print(f"\n{len(edits)} files to edit ({total} lines), {len(moves)} to rename.")

    if "--apply" not in args:
        print("Dry run: nothing was changed. Add --apply to make the changes.")
        return

    touched = sorted(set(edits) | set(moves))
    if not touched:
        return
    dirty = git("status", "--porcelain", "--", *touched).strip()
    if dirty:
        sys.exit(f"Stopped, nothing changed. Commit or stash these first:\n{dirty}")
    clashes = [d for d in moves.values() if (ROOT / d).exists()]
    if clashes:
        sys.exit("Stopped, nothing changed. Already exists:\n" + "\n".join(clashes))

    for path, (_, new) in edits.items():
        (ROOT / path).write_bytes(new.encode("utf-8"))
    for src, dst in moves.items():
        (ROOT / dst).parent.mkdir(parents=True, exist_ok=True)
        git("mv", "--", src, dst)
    print("Applied. Nothing is committed.")


if __name__ == "__main__":
    main()
