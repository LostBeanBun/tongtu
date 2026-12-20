#!/usr/bin/env bash
set -euo pipefail

# build.sh — 跨平台编译 Tongtu（macOS / Linux）
# 用法:
#   ./build.sh                 # 按当前系统与架构编译
#   GOOS=linux GOARCH=amd64 ./build.sh

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VERSION="${VERSION:-}"
if [ -z "$VERSION" ]; then
  if [ -f "$ROOT_DIR/VERSION" ]; then
    VERSION="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION")"
  else
    VERSION="0.0.0-dev"
  fi
fi

case "$VERSION" in
  ''|*[!A-Za-z0-9._+-]*) echo "无效版本号: $VERSION" >&2; exit 2 ;;
esac

TARGET_OS="${GOOS:-$(go env GOOS)}"
TARGET_ARCH="${GOARCH:-$(go env GOARCH)}"
OUTPUT="${OUTPUT:-$ROOT_DIR/dist/tongtu}"

if [ "$TARGET_OS" = "darwin" ]; then
  mkdir -p "$(dirname "$OUTPUT")"
  ROOT_REAL="$(cd "$ROOT_DIR" && pwd -P)"
  OUTPUT_DIR_REAL="$(cd "$(dirname "$OUTPUT")" && pwd -P)"
  APP_DIR="$OUTPUT_DIR_REAL/Tongtu.app"
  case "$APP_DIR" in
    "$ROOT_REAL"/*) ;;
    *) echo "拒绝在项目目录外重建应用包: $APP_DIR" >&2; exit 2 ;;
  esac
fi

if [ "$TARGET_OS" = "windows" ] && [[ "$OUTPUT" != *.exe ]]; then
  OUTPUT="${OUTPUT}.exe"
fi

if [ "$TARGET_OS" = "darwin" ]; then
  # macOS fyne.io/systray 依赖 Cocoa CGO
  export CGO_ENABLED="${CGO_ENABLED:-1}"
else
  export CGO_ENABLED="${CGO_ENABLED:-0}"
fi

LDFLAGS="-s -w -X main.Version=$VERSION"
if [ "$TARGET_OS" = "windows" ]; then
  LDFLAGS="$LDFLAGS -H windowsgui"
fi

mkdir -p "$(dirname "$OUTPUT")"
echo "编译中（v${VERSION} · ${TARGET_OS}/${TARGET_ARCH} · CGO_ENABLED=${CGO_ENABLED}）..."
(cd "$ROOT_DIR" && GOOS="$TARGET_OS" GOARCH="$TARGET_ARCH" go build -trimpath -ldflags "$LDFLAGS" -o "$OUTPUT" ./cmd/tongtu)
echo "编译完成: $OUTPUT"

if [ "$TARGET_OS" = "darwin" ]; then
  rm -rf "$APP_DIR"
  mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
  cp "$OUTPUT" "$APP_DIR/Contents/MacOS/tongtu"
  chmod +x "$APP_DIR/Contents/MacOS/tongtu"
  ICON_PLIST=""
  if [ -f "$ROOT_DIR/internal/icon/icon.png" ] && command -v sips >/dev/null 2>&1; then
    if sips -s format icns -z 256 256 "$ROOT_DIR/internal/icon/icon.png" --out "$APP_DIR/Contents/Resources/AppIcon.icns" >/dev/null 2>&1; then
      ICON_PLIST="  <key>CFBundleIconFile</key>
  <string>AppIcon</string>"
    fi
  fi
  cat > "$APP_DIR/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>Tongtu</string>
  <key>CFBundleDisplayName</key>
  <string>通途</string>
  <key>CFBundleIdentifier</key>
  <string>com.tongtu.app</string>
${ICON_PLIST}
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundleExecutable</key>
  <string>tongtu</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>LSMinimumSystemVersion</key>
  <string>11.0</string>
  <key>LSUIElement</key>
  <true/>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
PLIST
  echo "已生成 macOS 应用包（无终端窗口、仅驻留菜单栏）: $APP_DIR"
fi
