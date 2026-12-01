import json
import stat
import subprocess
import sys
from pathlib import Path


def load_rules(cwd):
    git = subprocess.run(
        ["git", "rev-parse", "--show-toplevel"],
        cwd=cwd,
        capture_output=True,
        text=True,
        check=False,
    )
    root = (Path(git.stdout.rstrip("\n")) if git.returncode == 0 else cwd).resolve()
    directory = root / ".agents" / "rules"
    if not directory.resolve().is_relative_to(root):
        raise ValueError(f"{directory} points outside the project")
    try:
        entries = sorted(directory.iterdir())
    except FileNotFoundError:
        return []

    rules = []
    for path in entries:
        if not path.name.endswith(".md"):
            continue
        target = path.resolve()
        if not target.is_relative_to(root):
            raise ValueError(f"{path} points outside the project")
        mode = target.stat().st_mode
        if stat.S_ISDIR(mode):
            continue
        if not stat.S_ISREG(mode):
            raise ValueError(f"{path} is not a regular file")
        try:
            content = target.read_text(encoding="utf-8")
        except UnicodeError as error:
            raise ValueError(f"{path} must be UTF-8") from error
        rules.append(f"## {path.relative_to(root)}\n\n{content}")
    return rules


def main():
    try:
        rules = load_rules(Path(json.load(sys.stdin)["cwd"]))
    except (OSError, ValueError, RuntimeError) as error:
        message = f"Cannot load project rules: {error}"
        print(json.dumps({
            "continue": False,
            "stopReason": message,
            "systemMessage": message,
        }))
        return

    if rules:
        guidance = (
            "Follow these supplemental project-root AGENTS.md instructions. "
            "Give applicable, more specific AGENTS.md guidance precedence."
        )
        print(json.dumps({
            "hookSpecificOutput": {
                "hookEventName": "SessionStart",
                "additionalContext": "\n\n".join([guidance, *rules]),
            }
        }))


if __name__ == "__main__":
    main()
