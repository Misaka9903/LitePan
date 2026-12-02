#!/usr/bin/env bash
# 跟随上游 LitePan 更新（merge 方式，不做 rebase）。
#
#   scripts/sync-upstream.sh --check   只预演，不碰工作区
#   scripts/sync-upstream.sh           取上游并合并到当前分支，自动重建位置的前端产物
#
# 合并后需要人工处理 planner 的源码冲突（见 维护说明.md 第 6 章），
# 然后跑 scripts/sync-upstream.sh --verify 做编译与测试。
set -euo pipefail
cd "$(dirname "$0")/.."

REMOTE=upstream
BRANCH=main

case "${1:-}" in
--check)
  git fetch "$REMOTE" "$BRANCH" --tags --quiet
  BASE=$(git merge-base HEAD "$REMOTE/$BRANCH")
  echo "== 上游新增提交 =="
  git --no-pager log --oneline "$BASE..$REMOTE/$BRANCH"
  echo
  echo "== 预演冲突文件（不改工作区） =="
  git merge-tree --write-tree --name-only HEAD "$REMOTE/$BRANCH" 2>/dev/null | tail -n +2 | grep -v '^$' | head -40 || true
  exit 0
  ;;
--verify)
  export GOTOOLCHAIN=auto GOFLAGS=-mod=mod
  echo "== go build =="; go build ./...
  echo "== go test ==";  go test -count=1 ./... 2>&1 | grep -Ev '^(ok|\?)' || true
  echo "== 前端 =="; (cd web && npm ci --no-audit --no-fund >/dev/null && npm run type-check && npm run build)
  echo "== 产物已重建，记得 git add internal/api/web =="
  exit 0
  ;;
esac

if [ -n "$(git status --porcelain)" ]; then
  echo "工作区不干净，先提交或 stash。" >&2
  exit 1
fi

git fetch "$REMOTE" "$BRANCH" --tags
BASE=$(git merge-base HEAD "$REMOTE/$BRANCH")
echo "== 上游新增提交 =="
git --no-pager log --oneline "$BASE..$REMOTE/$BRANCH"

git merge --no-commit --no-ff "$REMOTE/$BRANCH" || true

# 前端产物永远以本分支为准：合并期间一律丢弃，验证阶段用 npm run build 重建。
git rm -r -q --cached internal/api/web 2>/dev/null || true
rm -rf internal/api/web
git checkout HEAD -- internal/api/web
git add internal/api/web

echo
CONFLICTS=$(git diff --name-only --diff-filter=U || true)
if [ -n "$CONFLICTS" ]; then
  echo "== 待人工处理的源码冲突 =="
  echo "$CONFLICTS"
  echo
  echo "按 维护说明.md 第 6 章处理，然后：scripts/sync-upstream.sh --verify"
else
  echo "没有源码冲突。请先跑 scripts/sync-upstream.sh --verify，再 git commit 完成合并。"
fi
