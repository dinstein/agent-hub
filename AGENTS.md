# AgentHub

Use a separate worktree from `origin/main`. Keep each commit independently reviewable. Open a draft
PR, verify the checks for the head being landed, and land by fast-forward. Rebase only branches you own.

When a change touches an untrusted-input parser, choose its target from `make fuzz-list` and fuzz it.
At a security boundary, document which direction the check fails and why.
