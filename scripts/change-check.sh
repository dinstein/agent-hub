#!/usr/bin/env bash
set -euo pipefail

base=$1
landing_from=$2
if [[ -n "$landing_from" ]]; then
    head=$(git rev-parse --verify HEAD)
    before=$(git rev-parse --verify --end-of-options "$landing_from^{commit}")
    dirty=$(git status --porcelain)
    if [[ "$head" == "$before" && -z "$dirty" ]]; then
        exit 0
    fi
fi
merge_base=$(git merge-base -- "$base" HEAD)
changed=$(git diff --name-only --no-renames "$merge_base" --)
untracked=$(git ls-files --others --exclude-standard)
lane=docs
while IFS= read -r path; do
    case "$path" in
        ''|docs/*.md|.agents/skills/*.md|.agents/skills/*/agents/openai.yaml|AGENTS.md|CLAUDE.md|README.md|README.zh-CN.md|build/README.md) ;;
        *) lane=code; break ;;
    esac
done <<< "$changed"$'\n'"$untracked"

if [[ "$lane" == docs ]]; then
    printf '%s\n' docs-check buildrules
elif [[ -n "$landing_from" ]]; then
    printf '%s\n' ci-landing
else
    printf '%s\n' ci
fi
