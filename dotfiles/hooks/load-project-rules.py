import json
import stat
import sys
from pathlib import Path


def find_root(cwd):
    resolved_cwd = cwd.resolve()
    for parent in (resolved_cwd, *resolved_cwd.parents):
        if (parent / ".jj").exists() or (parent / ".git").exists():
            return parent
    return resolved_cwd


def find_main_root(root):
    jj_repo = root / ".jj" / "repo"
    if jj_repo.is_file():
        raw = jj_repo.read_text(encoding="utf-8").strip()
        if raw:
            repo_path = Path(raw)
            if not repo_path.is_absolute():
                repo_path = root / ".jj" / repo_path
            resolved = repo_path.resolve()
            if resolved.name == "repo" and resolved.parent.name == ".jj":
                return resolved.parent.parent

    dot_git = root / ".git"
    if dot_git.is_file():
        first_line = dot_git.read_text(encoding="utf-8").partition("\n")[0].strip()
        if first_line.startswith("gitdir:"):
            raw_gitdir = first_line.split(":", 1)[1].strip()
            if raw_gitdir:
                gitdir = Path(raw_gitdir)
                if not gitdir.is_absolute():
                    gitdir = root / gitdir
                gitdir = gitdir.resolve()
                commondir = gitdir / "commondir"
                if commondir.is_file():
                    raw_common = commondir.read_text(encoding="utf-8").strip()
                    if raw_common:
                        common = Path(raw_common)
                        if not common.is_absolute():
                            common = gitdir / common
                        common = common.resolve()
                        if common.name == ".git":
                            return common.parent
    return None


def allowed_roots(root):
    roots = [root]
    main_root = find_main_root(root)
    if main_root is not None and main_root not in roots:
        roots.append(main_root)

    allowed = list(roots)
    home = Path.home().resolve()
    for base in roots:
        dotfiles = base / ".dotfiles"
        if not dotfiles.exists():
            continue
        resolved = dotfiles.resolve()
        # Reject .dotfiles links that widen trust to ~, /, or an ancestor of root.
        if resolved == home or root.is_relative_to(resolved):
            continue
        if resolved not in allowed:
            allowed.append(resolved)
    return allowed


def load_rules(cwd):
    root = find_root(cwd)
    allowed = allowed_roots(root)
    directory = root / ".agents" / "rules"
    if directory.is_symlink() and not directory.exists():
        return [], [f"Broken symlink at {directory}"]
    if not directory.is_dir():
        return [], []

    dir_target = directory.resolve()
    if not any(dir_target.is_relative_to(base) for base in allowed):
        return [], [f"Skipping {directory}: points outside allowed project roots"]

    rules = []
    warnings = []
    for path in sorted(directory.iterdir()):
        if not path.name.endswith(".md"):
            continue
        if path.is_symlink() and not path.exists():
            warnings.append(f"Skipping broken rule symlink: {path}")
            continue
        target = path.resolve()
        if not any(target.is_relative_to(base) for base in allowed):
            warnings.append(f"Skipping {path}: points outside allowed project roots")
            continue
        if not target.name.endswith(".md"):
            warnings.append(f"Skipping {path}: target must end with .md")
            continue
        mode = target.stat().st_mode
        if stat.S_ISDIR(mode):
            continue
        if not stat.S_ISREG(mode):
            warnings.append(f"Skipping {path}: not a regular file")
            continue
        try:
            content = target.read_text(encoding="utf-8")
        except UnicodeError:
            warnings.append(f"Skipping {path}: must be UTF-8")
            continue
        rules.append(f"## {path.relative_to(root)}\n\n{content}")
    return rules, warnings


def main():
    try:
        payload = json.load(sys.stdin)
        if not isinstance(payload, dict):
            raise ValueError("hook input must be a JSON object")
        event_name = payload.get("hook_event_name") or "SessionStart"
        if not isinstance(event_name, str):
            raise ValueError("hook_event_name must be a string")
        cwd = payload["cwd"]
        if not isinstance(cwd, str) or not cwd:
            raise ValueError("cwd must be a non-empty string")
        rules, warnings = load_rules(Path(cwd))
    except Exception as error:
        print(json.dumps({"systemMessage": f"Cannot load project rules: {error}"}))
        return

    output = {}
    if warnings:
        output["systemMessage"] = "\n".join(warnings)
    if rules:
        guidance = (
            "Follow these supplemental project-root instructions (.agents/rules). "
            "Give applicable, more specific AGENTS.md or CLAUDE.md guidance precedence."
        )
        output["hookSpecificOutput"] = {
            "hookEventName": event_name,
            "additionalContext": "\n\n".join([guidance, *rules]),
        }
    if output:
        print(json.dumps(output))


if __name__ == "__main__":
    main()
