#!/bin/sh
set -e

case $(uname -sm) in
  "Darwin arm64") target=darwin-arm64 ;;
  "Darwin x86_64") target=darwin-x64 ;;
  "Linux aarch64"|"Linux arm64") target=linux-arm64 ;;
  "Linux x86_64") target=linux-x64 ;;
  *) echo "Unsupported platform: $(uname -sm)" >&2; exit 1 ;;
esac

bin_dir="${HOME:?}/.esm.sh/bin"
mkdir -p "$bin_dir"
tmp=$(mktemp -d "$bin_dir/.install.XXXXXX")
trap 'rm -f "$tmp/cli.gz" "$tmp/cli"; rmdir "$tmp"' EXIT
curl --fail --location --progress-bar --output "$tmp/cli.gz" \
  "https://github.com/esm-dev/esm.sh/releases/latest/download/cli-${target}.gz"
gunzip -c "$tmp/cli.gz" > "$tmp/cli"
[ -s "$tmp/cli" ] || { echo "Empty CLI download" >&2; exit 1; }
chmod 755 "$tmp/cli"
mv -f "$tmp/cli" "$bin_dir/esm.sh"
echo "Installed $bin_dir/esm.sh"

case ":$PATH:" in
  *":$bin_dir:"*) exit 0 ;;
esac

config_dir=${XDG_CONFIG_HOME:-$HOME/.config}
line='export PATH="$HOME/.esm.sh/bin:$PATH"'
previous="export PATH=$bin_dir:\$PATH"
case ${SHELL##*/} in
  fish)
    set -- "$config_dir/fish/config.fish"
    line='fish_add_path "$HOME/.esm.sh/bin"'
    previous="fish_add_path $bin_dir"
    ;;
  zsh) set -- "$HOME/.zshrc" "$HOME/.zshenv" "$config_dir/zsh/.zshrc" "$config_dir/zsh/.zshenv" ;;
  bash) set -- "$HOME/.bashrc" "$HOME/.bash_profile" "$HOME/.profile" "$config_dir/bash/.bashrc" "$config_dir/bash/.bash_profile" ;;
  ash|sh|dash) set -- "$HOME/.ashrc" "$HOME/.profile" ;;
  *) set -- ;;
esac

for file do
  [ -f "$file" ] || continue
  if grep -Fxq -e "$line" -e "$previous" "$file"; then
    exit 0
  fi
  [ -w "$file" ] || break
  printf '\n# esm.sh\n%s\n' "$line" >> "$file"
  echo "Updated $file. Restart your shell to use esm.sh."
  exit 0
done
printf 'Add this line to your shell profile:\n  %s\n' "$line"
