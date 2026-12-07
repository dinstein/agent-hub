# AgentHub

Use a separate worktree from `origin/main`. Keep each commit independently reviewable and signed. Open a
draft PR, verify the checks for the head being landed, and land by fast-forward. Rebase only branches you own.

Landing keeps the author's signed commits ([decision 0012](docs/decisions/0012-land-by-fast-forward.md)):
- The head contains the latest main: `git fetch origin && git merge-base --is-ancestor origin/main <head>`.
  If it does not, the author rebases (signed), pushes, and waits for CI to pass again.
- On an up-to-date main: `git merge --ff-only <head> && git push origin <head>:main`. No GitHub merge
  button: Rebase and Squash replace the author's commits; Create a merge commit keeps them but adds a merge.
- Afterwards, `gh pr view <n> --json mergeCommit,headRefOid` shows the same commit twice, and every new
  commit has `verification.verified` true.

When a change touches an untrusted-input parser, choose its target from `make fuzz-list` and fuzz it.
At a security boundary, document which direction the check fails and why.
