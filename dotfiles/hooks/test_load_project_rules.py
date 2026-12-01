import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("load-project-rules.py")


def run_hook(payload):
    raw = payload if isinstance(payload, str) else json.dumps(payload)
    proc = subprocess.run(
        [sys.executable, str(SCRIPT)],
        input=raw,
        text=True,
        capture_output=True,
        check=True,
    )
    return json.loads(proc.stdout) if proc.stdout.strip() else None


class LoadProjectRulesTests(unittest.TestCase):
    def test_event_names_and_sorting(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td).resolve()
            rules = root / ".agents" / "rules"
            rules.mkdir(parents=True)
            (rules / "b.md").write_text("Rule B", encoding="utf-8")
            (rules / "a.md").write_text("Rule A", encoding="utf-8")
            (rules / "ignore.txt").write_text("Ignore", encoding="utf-8")
            (rules / "subdir.md").mkdir()

            for event_in, event_out in [
                ("SessionStart", "SessionStart"),
                ("SubagentStart", "SubagentStart"),
                (None, "SessionStart"),
            ]:
                payload = {"cwd": str(root)}
                if event_in is not None:
                    payload["hook_event_name"] = event_in
                out = run_hook(payload)
                hook_out = out["hookSpecificOutput"]
                self.assertEqual(hook_out["hookEventName"], event_out)
                ctx = hook_out["additionalContext"]
                self.assertLess(ctx.index("## .agents/rules/a.md"), ctx.index("## .agents/rules/b.md"))
                self.assertNotIn("Ignore", ctx)
                self.assertNotIn("subdir.md", ctx)

    def test_no_rules_dir_returns_empty(self):
        with tempfile.TemporaryDirectory() as td:
            self.assertIsNone(run_hook({"hook_event_name": "SubagentStart", "cwd": td}))

    def test_nested_git_inside_jj_and_subdirectory(self):
        with tempfile.TemporaryDirectory() as td:
            base = Path(td).resolve()
            (base / ".jj").mkdir()
            (base / ".agents" / "rules").mkdir(parents=True)
            (base / ".agents" / "rules" / "outer.md").write_text("Outer", encoding="utf-8")

            inner = base / "subproject"
            sub = inner / "src"
            sub.mkdir(parents=True)
            (inner / ".git").mkdir()
            (inner / ".agents" / "rules").mkdir(parents=True)
            (inner / ".agents" / "rules" / "inner.md").write_text("Inner", encoding="utf-8")

            out = run_hook({"hook_event_name": "SessionStart", "cwd": str(sub)})
            ctx = out["hookSpecificOutput"]["additionalContext"]
            self.assertIn("Inner", ctx)
            self.assertNotIn("Outer", ctx)

            # Non-colocated jj workspace from a subdirectory
            jj_ws = base / "jj-only"
            jj_sub = jj_ws / "pkg"
            jj_sub.mkdir(parents=True)
            (jj_ws / ".jj").mkdir()
            (jj_ws / ".agents" / "rules").mkdir(parents=True)
            (jj_ws / ".agents" / "rules" / "jj.md").write_text("JJ rule", encoding="utf-8")

            out_jj = run_hook({"hook_event_name": "SubagentStart", "cwd": str(jj_sub)})
            self.assertIn("JJ rule", out_jj["hookSpecificOutput"]["additionalContext"])

    def test_dotlink_git_worktree_and_external_dotfiles(self):
        with tempfile.TemporaryDirectory() as td:
            base = Path(td).resolve()
            main_repo = base / "repo"
            (main_repo / ".git" / "worktrees" / "wt1").mkdir(parents=True)
            (main_repo / ".git" / "worktrees" / "wt1" / "commondir").write_text("../..\n", encoding="utf-8")

            external_dotfiles = base / "external-dotfiles"
            (external_dotfiles / ".agents" / "rules").mkdir(parents=True)
            (external_dotfiles / ".agents" / "rules" / "shared.md").write_text("Shared rule", encoding="utf-8")
            (main_repo / ".dotfiles").symlink_to(external_dotfiles)

            worktree = base / "repo-wt1"
            (worktree / ".agents" / "rules").mkdir(parents=True)
            (worktree / ".git").write_text(
                f"gitdir: {main_repo / '.git' / 'worktrees' / 'wt1'}\n",
                encoding="utf-8",
            )
            (worktree / ".agents" / "rules" / "shared.md").symlink_to(
                main_repo / ".dotfiles" / ".agents" / "rules" / "shared.md"
            )

            out = run_hook({"hook_event_name": "SubagentStart", "cwd": str(worktree)})
            ctx = out["hookSpecificOutput"]["additionalContext"]
            self.assertIn("## .agents/rules/shared.md", ctx)
            self.assertIn("Shared rule", ctx)
            self.assertNotIn("systemMessage", out)

    def test_dotlink_secondary_jj_workspace(self):
        with tempfile.TemporaryDirectory() as td:
            base = Path(td).resolve()
            main_ws = base / "main-ws"
            (main_ws / ".jj" / "repo").mkdir(parents=True)
            (main_ws / ".dotfiles" / ".agents" / "rules").mkdir(parents=True)
            (main_ws / ".dotfiles" / ".agents" / "rules" / "ws.md").write_text("WS rule", encoding="utf-8")

            sec_ws = base / "sec-ws"
            (sec_ws / ".jj").mkdir(parents=True)
            (sec_ws / ".jj" / "repo").write_text(str(main_ws / ".jj" / "repo"), encoding="utf-8")
            (sec_ws / ".agents" / "rules").mkdir(parents=True)
            (sec_ws / ".agents" / "rules" / "ws.md").symlink_to(
                main_ws / ".dotfiles" / ".agents" / "rules" / "ws.md"
            )

            out = run_hook({"hook_event_name": "SessionStart", "cwd": str(sec_ws)})
            self.assertIn("WS rule", out["hookSpecificOutput"]["additionalContext"])

    def test_rejects_outside_root_and_non_md_targets_without_dropping_valid_rules(self):
        with tempfile.TemporaryDirectory() as td:
            base = Path(td).resolve()
            outside = base / "secret.md"
            outside.write_text("SECRET", encoding="utf-8")

            repo = base / "repo"
            rules = repo / ".agents" / "rules"
            rules.mkdir(parents=True)
            (repo / ".git").mkdir()
            (repo / "notes.txt").write_text("NOT MD", encoding="utf-8")

            (rules / "01-valid.md").write_text("Valid rule", encoding="utf-8")
            (rules / "02-escape.md").symlink_to(outside)
            (rules / "03-nonmd.md").symlink_to(repo / "notes.txt")
            (rules / "04-broken.md").symlink_to(repo / "missing.md")

            # Also ensure .dotfiles -> ancestor dir does not widen trust to outside/secret.md
            (repo / ".dotfiles").symlink_to(base)

            out = run_hook({"hook_event_name": "SessionStart", "cwd": str(repo)})
            ctx = out["hookSpecificOutput"]["additionalContext"]
            self.assertIn("Valid rule", ctx)
            self.assertNotIn("SECRET", ctx)
            self.assertNotIn("NOT MD", ctx)
            self.assertIn("outside allowed project roots", out["systemMessage"])
            self.assertIn("target must end with .md", out["systemMessage"])
            self.assertIn("broken rule symlink", out["systemMessage"])

    def test_broken_rules_dir_symlink_and_empty_git_file(self):
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td).resolve()
            (repo / ".git").write_text("", encoding="utf-8")
            (repo / ".agents").mkdir()
            (repo / ".agents" / "rules").symlink_to(repo / "nonexistent")

            out = run_hook({"hook_event_name": "SubagentStart", "cwd": str(repo)})
            self.assertIn("Broken symlink", out["systemMessage"])
            self.assertNotIn("hookSpecificOutput", out)
            self.assertNotIn("continue", out)

    def test_malformed_payloads_fail_open_with_system_message(self):
        for payload in ["[]", "{}"]:
            out = run_hook(payload)
            self.assertIn("Cannot load project rules", out["systemMessage"])
            self.assertNotIn("continue", out)


if __name__ == "__main__":
    unittest.main()
