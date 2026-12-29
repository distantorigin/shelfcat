#!/bin/sh
# Installs Shelfcat for the person who runs this. It doesn't need root.
#
#   ./install.sh            install, or update
#   ./install.sh --remove   remove; your friends and settings are kept
set -eu

here=$(cd "$(dirname "$0")" && pwd)
bin="$HOME/.local/bin"
data="${XDG_DATA_HOME:-$HOME/.local/share}"
program="$bin/shelfcat"
entry="$data/applications/shelfcat.desktop"
icon="$data/icons/hicolor/256x256/apps/shelfcat.png"
autostart="${XDG_CONFIG_HOME:-$HOME/.config}/autostart/shelfcat.desktop"

if [ "${1:-}" = "--remove" ]; then
  if [ -x "$program" ]; then "$program" stop >/dev/null || true; fi
  rm -f "$program" "$entry" "$icon" "$autostart"
  echo "Removed. Your friends list and settings are still in ${XDG_CONFIG_HOME:-$HOME/.config}/shelfcat."
  exit 0
fi

case "$(uname -m)" in
  x86_64 | amd64) arch=x64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "Shelfcat isn't available for this kind of processor ($(uname -m))." >&2; exit 1 ;;
esac

mkdir -p "$bin" "$(dirname "$entry")" "$(dirname "$icon")"
cp "$here/shelfcat-$arch" "$program.new"
chmod 755 "$program.new"
"$program.new" stop >/dev/null || true
mv -f "$program.new" "$program"
cp "$here/icon.png" "$icon"
cat > "$entry" <<END
[Desktop Entry]
Type=Application
Name=Shelfcat
Comment=Search your friends' Audiobookshelf servers
Exec="$program" --dialog
Icon=shelfcat
Categories=AudioVideo;Audio;Network;
END

echo "Installed. Choose Shelfcat in your applications menu, or run: $program"
case ":$PATH:" in
  *":$bin:"*) ;;
  *) echo "To run it as just \"shelfcat\", add $bin to your PATH." ;;
esac
