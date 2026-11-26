#!/bin/sh
# Buduje YTMusicDL na Windows i Maca. Wymaga tylko Go (brew install go). Wynik w folderze dist/.
set -e
cd "$(dirname "$0")"
rm -rf dist && mkdir -p dist
export CGO_ENABLED=0
LD="-s -w"

echo "-> Windows (64-bit)"
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LD -H=windowsgui" -o dist/YTMusicDL.exe .

echo "-> macOS"
GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$LD" -o dist/YTMusicDL-mac-arm64 .
GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$LD" -o dist/YTMusicDL-mac-intel .

# Aplikacja YTMusicDL.app (dwuklik, bez terminala)
APP=dist/YTMusicDL.app
mkdir -p "$APP/Contents/MacOS"
if command -v lipo >/dev/null 2>&1; then
  lipo -create -output "$APP/Contents/MacOS/YTMusicDL" dist/YTMusicDL-mac-arm64 dist/YTMusicDL-mac-intel   # uniwersalna
else
  cp dist/YTMusicDL-mac-arm64 "$APP/Contents/MacOS/YTMusicDL"
fi
chmod +x "$APP/Contents/MacOS/YTMusicDL"
cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleName</key><string>YT Music DL</string>
  <key>CFBundleIdentifier</key><string>local.ytmusicdl</string>
  <key>CFBundleExecutable</key><string>YTMusicDL</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>LSUIElement</key><true/>
</dict></plist>
PLIST
echo; ls -1 dist
