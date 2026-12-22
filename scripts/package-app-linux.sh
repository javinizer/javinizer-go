#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -lt 3 ]; then
	echo "usage: $0 <binary> <output.AppImage> <version> [icon.png]" >&2
	exit 64
fi

binary="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
mkdir -p "$(dirname "$2")"
out_appimage="$(cd "$(dirname "$2")" && pwd)/$(basename "$2")"
version="$3"
icon="${4:-}"

if [ -z "$icon" ]; then
	script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
	repo_icon="$script_dir/../internal/desktop/icons/javinizer.png"
	if [ -f "$repo_icon" ]; then
		icon="$repo_icon"
	fi
fi

if [ ! -f "$binary" ]; then
	echo "error: binary not found: $binary" >&2
	exit 1
fi

arch="$(uname -m)"
case "$arch" in
	x86_64)  ld_arch="x86_64" ;;
	aarch64|arm64) ld_arch="aarch64" ;;
	*) echo "error: unsupported architecture: $arch" >&2; exit 1 ;;
esac

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT
appdir="$workdir/AppDir"
mkdir -p "$appdir/usr/bin"

cp "$binary" "$appdir/usr/bin/javinizer"
chmod +x "$appdir/usr/bin/javinizer"

if [ -n "$icon" ] && [ -f "$icon" ]; then
	cp "$icon" "$appdir/javinizer.png"
else
	printf '%s' 'iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAYAAACqaXHeAAAAYklEQVR42u3QQREAAAgDoOW2/MzhyYMCJNO+JkCAAAECBAgQIECAAAECBAgQIECAAAECBAgQIECAAAECBAgQIECAAAECBAgQIECAAAECBAgQIECAAAECBAgQIECAAAECBNy3jQKCSm4czloAAAAASUVORK5CYII=' \
		| base64 -d > "$appdir/javinizer.png"
fi
icon_args=(--icon-file "$appdir/javinizer.png")

cat > "$appdir/javinizer.desktop" <<EOF
[Desktop Entry]
Name=Javinizer
Comment=JAV metadata scraper and organizer
Exec=javinizer
Icon=javinizer
Type=Application
Categories=Utility;
Terminal=false
X-AppImage-Version=${version}
EOF

export APPIMAGE_EXTRACT_AND_RUN=1
export ARCH="$ld_arch"
export LD_LIBRARY_PATH="${LD_LIBRARY_PATH:-}"
export PATH="$workdir:$PATH"

LINUXDEPLOY_VERSION="1-alpha-20251107-1"
LINUXDEPLOY_PLUGIN_GTK_REF="7a3fbc31a9e5075073ff8790f26effbac5f84453"
LINUXDEPLOY_SHA256_X86_64="c20cd71e3a4e3b80c3483cef793cda3f4e990aca14014d23c544ca3ce1270b4d"
LINUXDEPLOY_SHA256_AARCH64="620095110d693282b8ebeb244a95b5e911cf8f65f76c88b4b47d16ae6346fcff"
LINUXDEPLOY_PLUGIN_GTK_SHA256="b0f4cbc684a0103a9651f0955b635eaea0096b3a66c0f5a2c2aa337960375171"

case "$ld_arch" in
	x86_64)  linuxdeploy_sha256="$LINUXDEPLOY_SHA256_X86_64" ;;
	aarch64) linuxdeploy_sha256="$LINUXDEPLOY_SHA256_AARCH64" ;;
esac

verify_sha256() {
	local file="$1" expected="$2"
	local actual
	if command -v sha256sum >/dev/null 2>&1; then
		actual="$(sha256sum "$file" | awk '{print $1}')"
	else
		actual="$(shasum -a 256 "$file" | awk '{print $1}')"
	fi
	if [ "$actual" != "$expected" ]; then
		echo "error: sha256 mismatch for $file" >&2
		echo "  expected: $expected" >&2
		echo "  actual:   $actual" >&2
		echo "  if this is an intentional tooling update, refresh the pinned hash in $0" >&2
		exit 1
	fi
}

echo "Downloading linuxdeploy $LINUXDEPLOY_VERSION ($ld_arch)..."
curl -fsSL --connect-timeout 10 --max-time 120 -o "$workdir/linuxdeploy" \
	"https://github.com/linuxdeploy/linuxdeploy/releases/download/${LINUXDEPLOY_VERSION}/linuxdeploy-${ld_arch}.AppImage"
verify_sha256 "$workdir/linuxdeploy" "$linuxdeploy_sha256"
chmod +x "$workdir/linuxdeploy"

echo "Downloading linuxdeploy-plugin-gtk ($LINUXDEPLOY_PLUGIN_GTK_REF)..."
curl -fsSL --connect-timeout 10 --max-time 60 -o "$workdir/linuxdeploy-plugin-gtk.sh" \
	"https://raw.githubusercontent.com/linuxdeploy/linuxdeploy-plugin-gtk/${LINUXDEPLOY_PLUGIN_GTK_REF}/linuxdeploy-plugin-gtk.sh"
verify_sha256 "$workdir/linuxdeploy-plugin-gtk.sh" "$LINUXDEPLOY_PLUGIN_GTK_SHA256"
chmod +x "$workdir/linuxdeploy-plugin-gtk.sh"

cd "$workdir"
"$workdir/linuxdeploy" \
	--appdir "$appdir" \
	--plugin gtk \
	--output appimage \
	--desktop-file "$appdir/javinizer.desktop" \
	"${icon_args[@]}"

produced="$(ls ./*.AppImage 2>/dev/null | head -1 || true)"
if [ -z "$produced" ] || [ ! -f "$produced" ]; then
	echo "error: linuxdeploy did not produce an AppImage in $workdir" >&2
	exit 1
fi

mv "$produced" "$out_appimage"
chmod +x "$out_appimage"
echo "packaged: $out_appimage ($ld_arch)"
