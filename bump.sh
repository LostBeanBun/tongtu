#!/usr/bin/env bash
set -euo pipefail

# bump.sh — 跨平台（macOS / Linux）统一修改版本号（VERSION + cmd/tongtu/root.go）
# 用法:
#   ./bump.sh patch      # 1.3.0 -> 1.3.1
#   ./bump.sh minor      # 1.3.0 -> 1.4.0
#   ./bump.sh major      # 1.3.0 -> 2.0.0
#   ./bump.sh 1.4.0      # 直接指定版本号

if [ $# -ne 1 ]; then
  echo "用法: $0 <patch|minor|major|x.y.z>" >&2
  exit 2
fi

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VERSION_FILE="$ROOT_DIR/VERSION"
VERSION_GO="$ROOT_DIR/cmd/tongtu/root.go"

[ -f "$VERSION_FILE" ] || { echo "找不到 $VERSION_FILE" >&2; exit 1; }
[ -f "$VERSION_GO" ] || { echo "找不到 $VERSION_GO" >&2; exit 1; }

CURRENT="$(tr -d '[:space:]' < "$VERSION_FILE")"
if ! [[ "$CURRENT" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
  echo "当前 VERSION 不是 x.y.z 形式: $CURRENT" >&2
  exit 1
fi
MAJ="${BASH_REMATCH[1]}"
MIN="${BASH_REMATCH[2]}"
PAT="${BASH_REMATCH[3]}"

TARGET="$1"
case "$TARGET" in
  patch) NEW="${MAJ}.${MIN}.$((PAT + 1))" ;;
  minor) NEW="${MAJ}.$((MIN + 1)).0" ;;
  major) NEW="$((MAJ + 1)).0.0" ;;
  *)
    if ! [[ "$TARGET" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      echo "参数须为 patch / minor / major 或 x.y.z 版本号，收到: $TARGET" >&2
      exit 2
    fi
    NEW="$TARGET"
    ;;
esac

if [ "$NEW" = "$CURRENT" ]; then
  echo "版本号没有变化: $CURRENT" >&2
  exit 1
fi

# VERSION 为无换行纯文本
printf '%s' "$NEW" > "$VERSION_FILE"

# 同步 cmd/tongtu/root.go 中的 var Version 声明（不引入 BOM）
python3 - "$VERSION_GO" "$NEW" <<'PY'
import re, sys
path, new_ver = sys.argv[1], sys.argv[2]
with open(path, "r", encoding="utf-8") as f:
    src = f.read()
out, n = re.subn(r'var Version = "\d+\.\d+\.\d+"', f'var Version = "{new_ver}"', src, count=1)
if n != 1:
    sys.exit("未能在 cmd/tongtu/root.go 中找到 var Version 声明")
with open(path, "w", encoding="utf-8", newline="\n") as f:
    f.write(out)
PY

echo "版本号: $CURRENT -> $NEW"
echo "  已更新 VERSION 与 cmd/tongtu/root.go"
echo "  请同步补充 CHANGELOG.md 顶部条目并执行 ./build.sh 验证"
