#!/usr/bin/env bash
# Instala el cliente wappy en Linux, WSL o macOS: descarga el binario del último release (verifica el SHA-256),
# lo empareja con tu central y, si hay systemd de usuario, lo deja como servicio.
#
#   curl -fsSL https://raw.githubusercontent.com/jvaldesbit/wappy-agent/main/install.sh | bash -s -- \
#       --server https://TU-CENTRAL CODIGO NOMBRE
set -euo pipefail
REPO="jvaldesbit/wappy-agent"
SERVER=""; ARGS=()
while [ $# -gt 0 ]; do case "$1" in --server) SERVER="${2:?falta la URL}"; shift 2;; *) ARGS+=("$1"); shift;; esac; done
CODE="${ARGS[0]:-}"; NAME="${ARGS[1]:-$(hostname)}"
[ -n "$SERVER" ] && [ -n "$CODE" ] || { echo "uso: install.sh --server https://central CODIGO [NOMBRE]" >&2; exit 2; }
case "$SERVER" in https://*) ;; *) echo "la central debe ser https://" >&2; exit 2;; esac

os=linux; [ "$(uname -s)" = Darwin ] && os=darwin
case "$(uname -m)" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) echo "arquitectura no soportada: $(uname -m)" >&2; exit 1;; esac
[ "$os-$arch" = darwin-amd64 ] && { echo "macOS Intel no tiene binario; compila desde el código (go build)" >&2; exit 1; }
asset="wappy-$os-$arch"; base="https://github.com/$REPO/releases/latest/download"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT

echo "→ descargando $asset"
curl -fsSL "$base/$asset" -o "$tmp/$asset"
curl -fsSL "$base/SHA256SUMS" -o "$tmp/SHA256SUMS"
want="$(grep " $asset\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)"
if command -v sha256sum >/dev/null; then got="$(sha256sum "$tmp/$asset" | cut -d' ' -f1)"; else got="$(shasum -a 256 "$tmp/$asset" | cut -d' ' -f1)"; fi
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "✗ el SHA-256 no coincide; abortando" >&2; exit 1; }
echo "✓ SHA-256 verificado"

mkdir -p "$HOME/.local/bin"; install -m 0755 "$tmp/$asset" "$HOME/.local/bin/wappy"
"$HOME/.local/bin/wappy" agent --server "$SERVER" --pair "$CODE" --name "$NAME"

if command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1; then
  mkdir -p "$HOME/.config/systemd/user"
  cat > "$HOME/.config/systemd/user/wappy-agent.service" <<UNIT
[Unit]
Description=wappy agent (cliente de máquina)
After=network-online.target
[Service]
Environment=PATH=%h/.local/bin:%h/.npm-global/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=%h/.local/bin/wappy agent
Restart=always
RestartSec=5
[Install]
WantedBy=default.target
UNIT
  systemctl --user daemon-reload && systemctl --user enable --now wappy-agent
  echo "✓ servicio wappy-agent activo (systemctl --user status wappy-agent)"
  echo "  Para que siga corriendo sin sesión abierta: sudo loginctl enable-linger $USER"
else
  echo "✓ emparejado. Sin systemd de usuario: ejecuta 'wappy agent' (tmux, launchd…)."
fi
command -v orca >/dev/null || echo "⚠ 'orca' no está en el PATH: el cliente lo necesita para hablar con tus agentes."
