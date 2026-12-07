# 0012 — Land by fast-forward, never by a GitHub merge button

> **Status** active · **Behaviour** [AGENTS.md](../../AGENTS.md)

Main carries each author's own signed commits, exactly as reviewed, and no merge commits. Only a local
`git merge --ff-only` and a push does that. No GitHub button is a fast-forward, even when the branch is
already on the latest main. Rebase and merge rewrites the commits unsigned. #365–#367 landed that way: PR
commit `4a0854f` became `edc2b38`, with the same parent and tree but no signature. Squash and merge
replaces them with one commit signed by GitHub. Create a merge commit keeps them but adds a merge commit.
#353–#363, landed by fast-forward, kept every commit Verified. The unsigned commits already on main stay.

**Reopen this** if GitHub adds a merge method that keeps the PR's commits and adds no merge commit.
