#!/bin/sh
set -eu
umask 077

MODE="${1:-antigravity}"
REPO_URL="${DUET_REPO_URL:-https://github.com/YuhangJia123/duet-mcp.git}"
TMPDIR_WORK=""

cleanup() {
  if [ -n "$TMPDIR_WORK" ] && [ -d "$TMPDIR_WORK" ]; then
    rm -rf "$TMPDIR_WORK"
  fi
}
trap cleanup EXIT

find_repo() {
  if [ -n "${DUET_SRC:-}" ] && [ -d "$DUET_SRC/mcp/native" ]; then
    printf '%s\n' "$DUET_SRC"
    return
  fi
  if [ -f "./mcp/native/go.mod" ] && [ -d "./skill/codex/duet" ]; then
    pwd
    return
  fi
  command -v git >/dev/null 2>&1 || { echo "Error: git is required." >&2; exit 1; }
  TMPDIR_WORK=$(mktemp -d)
  git clone --depth 1 "$REPO_URL" "$TMPDIR_WORK/duet" >/dev/null 2>&1
  printf '%s\n' "$TMPDIR_WORK/duet"
}

backup_path() {
  src="$1"
  dst_root="$2"
  name="$3"
  if [ -e "$src" ] || [ -L "$src" ]; then
    mkdir -p "$dst_root"
    cp -Rp "$src" "$dst_root/$name"
  fi
}

install_codex_skill() {
  repo="$1"
  target="$HOME/.codex/skills/duet"
  stamp=$(date +%Y%m%d-%H%M%S)
  if [ -e "$target" ] || [ -L "$target" ]; then
    backup="$HOME/.codex/skills-backup-duet-$stamp"
    cp -Rp "$target" "$backup"
    echo "Backup saved: $backup"
  fi
  mkdir -p "$HOME/.codex/skills"
  rm -rf "$target"
  cp -R "$repo/skill/codex/duet" "$target"
  echo "Installed Duet Codex Skill -> $target"
  echo "Restart Codex and start a new conversation to use Duet."
}

install_antigravity() {
  repo="$1"
  command -v go >/dev/null 2>&1 || { echo "Error: Go 1.25+ is required (https://go.dev/dl/)." >&2; exit 1; }
  command -v python3 >/dev/null 2>&1 || { echo "Error: python3 is required to merge mcp_config.json safely." >&2; exit 1; }

  codex_bin=$(command -v codex 2>/dev/null || true)
  if [ -z "$codex_bin" ] && [ -x "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex" ]; then
    codex_bin="/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"
  fi
  claude_bin=$(command -v claude 2>/dev/null || true)
  if [ -z "$codex_bin" ] && [ -z "$claude_bin" ]; then
    echo "Error: neither 'codex' nor 'claude' CLI found in PATH. Install at least one first." >&2
    exit 1
  fi

  duet_home="$HOME/.local/share/duet"
  bin_dir="$HOME/.local/bin"
  skill_dir="$HOME/.gemini/config/skills/duet"
  mcp_cfg="$HOME/.gemini/config/mcp_config.json"
  stamp=$(date +%Y%m%d-%H%M%S)
  backup_dir="$HOME/.local/share/duet-backups/install-$stamp"

  backup_path "$duet_home/duet" "$backup_dir" "duet"
  backup_path "$mcp_cfg" "$backup_dir" "mcp_config.json"
  backup_path "$skill_dir" "$backup_dir" "skill"

  mkdir -p "$duet_home" "$bin_dir" "$skill_dir/references" "$HOME/.gemini/config"
  chmod 700 "$duet_home"

  stage_bin=$(mktemp "$duet_home/duet.stage.XXXXXXXX")
  (cd "$repo/mcp/native" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=duet" -o "$stage_bin" .)
  chmod 700 "$stage_bin"
  mv -f "$stage_bin" "$duet_home/duet"
  ln -sf "$duet_home/duet" "$bin_dir/duet"

  "$duet_home/duet" skill antigravity > "$skill_dir/SKILL.md"
  cp "$repo/skill/go/workers.md" "$skill_dir/references/workers.md"
  cp "$repo/skill/go/handoff.md" "$skill_dir/references/handoff.md"

  # Create duet.json only when absent (preserve existing user config)
  if [ ! -f "$duet_home/duet.json" ]; then
    CODEX_PATH="$codex_bin" CLAUDE_PATH="$claude_bin" DUET_JSON="$duet_home/duet.json" python3 - <<'PY'
import json, os

codex_cli = os.environ.get("CODEX_PATH", "")
claude_cli = os.environ.get("CLAUDE_PATH", "")
providers = {}
overrides = {}

if codex_cli:
    providers["codex-primary"] = {
        "backend": "codex",
        "cli": codex_cli,
        "max_concurrency": 16,
    }
if claude_cli:
    providers["claude-primary"] = {
        "backend": "claude",
        "cli": claude_cli,
        "max_concurrency": 16,
    }

if codex_cli and claude_cli:
    default_provider = "codex-primary"
    overrides = {"build": "claude-primary", "verify": "codex-primary"}
elif codex_cli:
    default_provider = "codex-primary"
else:
    default_provider = "claude-primary"

cfg = {
    "providers": providers,
    "default_provider": default_provider,
    "coordinator_keep": 200,
}
if overrides:
    cfg["overrides"] = overrides

path = os.environ["DUET_JSON"]
with open(path, "w", encoding="utf-8") as f:
    json.dump(cfg, f, indent=2)
    f.write("\n")
os.chmod(path, 0o600)
PY
    echo "Created default config: $duet_home/duet.json"
  else
    echo "Preserved existing config: $duet_home/duet.json"
  fi

  # Merge duet entry into ~/.gemini/config/mcp_config.json without touching other servers
  MCP_CFG="$mcp_cfg" DUET_BIN="$duet_home/duet" TOOLS_JSON="$repo/contracts/tools.json" python3 - <<'PY'
import json, os

cfg_path = os.environ["MCP_CFG"]
duet_bin = os.environ["DUET_BIN"]
with open(os.environ["TOOLS_JSON"], "r", encoding="utf-8") as f:
    tools = json.load(f)

data = {}
if os.path.exists(cfg_path):
    with open(cfg_path, "r", encoding="utf-8") as f:
        data = json.load(f)
servers = data.setdefault("mcpServers", {})
prev = servers.get("duet", {})
env = dict(prev.get("env", {}))
env.pop("CODEX_MCP_MAX_CONCURRENCY", None)
env.setdefault("CODEX_MCP_ALLOW_NON_GIT", "1")
env.setdefault("CODEX_MCP_MAX_FINAL", "8192")

servers["duet"] = {
    "command": duet_bin,
    "args": ["serve", "antigravity"],
    "env": env,
    "enabledTools": tools,
}
with open(cfg_path, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
    f.write("\n")
os.chmod(cfg_path, 0o600)
PY

  "$bin_dir/duet" doctor
  echo ""
  echo "Duet installed successfully!"
  echo "  Binary : $bin_dir/duet -> $duet_home/duet"
  echo "  Config : $duet_home/duet.json"
  echo "  Skill  : $skill_dir/SKILL.md"
  echo "  MCP    : $mcp_cfg"
  if [ -d "$backup_dir" ]; then
    echo "  Backup : $backup_dir"
  fi
  echo "Next: reload Antigravity, then ask it to run 'duet_list' to verify."
}

case "$MODE" in
  antigravity)
    repo=$(find_repo)
    install_antigravity "$repo"
    ;;
  codex)
    repo=$(find_repo)
    install_codex_skill "$repo"
    ;;
  *)
    echo "Usage: install.sh [antigravity|codex]" >&2
    exit 1
    ;;
esac
