#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -lt 3 ]; then
	echo "usage: $0 <binary> <output.app> <version> [icon.icns]" >&2
	exit 64
fi

binary="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
out_app="$2"
version="$3"
icon="${4:-}"

if [ ! -f "$binary" ]; then
	echo "error: binary not found: $binary" >&2
	exit 1
fi

app_name="$(basename "$out_app" .app)"
contents="$out_app/Contents"
macos_dir="$contents/MacOS"
resources_dir="$contents/Resources"

rm -rf "$out_app"
mkdir -p "$macos_dir" "$resources_dir"

cp "$binary" "$macos_dir/$app_name"
chmod +x "$macos_dir/$app_name"

if [ -n "$icon" ] && [ -f "$icon" ]; then
	cp "$icon" "$resources_dir/app.icns"
	icon_entry="<key>CFBundleIconFile</key>
	<string>app.icns</string>"
else
	icon_entry=""
fi

cat > "$contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>${app_name}</string>
	<key>CFBundleDisplayName</key>
	<string>${app_name}</string>
	<key>CFBundleExecutable</key>
	<string>${app_name}</string>
	<key>CFBundleIdentifier</key>
	<string>com.javinizer.javinizer-go</string>
	<key>CFBundleVersion</key>
	<string>${version}</string>
	<key>CFBundleShortVersionString</key>
	<string>${version}</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleSignature</key>
	<string>????</string>
	<key>LSMinimumSystemVersion</key>
	<string>11.0</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSAppTransportSecurity</key>
	<dict>
		<key>NSAllowsLocalNetworking</key>
		<true/>
	</dict>
	<key>LSUIElement</key>
	<false/>
	${icon_entry}
</dict>
</plist>
PLIST

touch "$out_app"

echo "packaged: $out_app"
