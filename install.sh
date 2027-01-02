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
  if [ -f "./mcp/native/go.mod" ] && [ -f "./skill/go/SKILL.md" ]; then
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

# install_binary REPO BACKUP_DIR: build the MCP and swap it in atomically.
install_binary() {
  repo="$1"
  duet_home="$HOME/.local/share/duet"
  bin_dir="$HOME/.local/bin"
  command -v go >/dev/null 2>&1 || { echo "Error: Go 1.25+ is required (https://go.dev/dl/)." >&2; exit 1; }
  backup_path "$duet_home/duet" "$2" "duet"
  mkdir -p "$duet_home" "$bin_dir"
  chmod 700 "$duet_home"
  stage_bin=$(mktemp "$duet_home/duet.stage.XXXXXXXX")
  (cd "$repo/mcp/native" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=duet" -o "$stage_bin" .)
  chmod 700 "$stage_bin"
  mv -f "$stage_bin" "$duet_home/duet"
  ln -sf "$duet_home/duet" "$bin_dir/duet"
  migrate_workers "$duet_home/duet.json" "$2"
}

# migrate_workers FILE BACKUP_DIR: an override is a list of workers, each
# ["provider","channel"] (["provider"] when it has no channels). Older values
# ("provider", "provider/channel", or lists of them) are rewritten; a bare
# provider becomes all of its channels in order. The original stays in BACKUP_DIR.
migrate_workers() {
  [ -f "$1" ] || return 0
  command -v python3 >/dev/null 2>&1 || { echo "Error: python3 is required to update duet.json overrides." >&2; exit 1; }
  backup_path "$1" "$2" "duet.json"
  DUET_JSON="$1" python3 - <<'PY'
import json, os
path = os.environ["DUET_JSON"]
with open(path, encoding="utf-8") as f:
    cfg = json.load(f)
providers = cfg.get("providers", {})

def pairs(entry):
    if isinstance(entry, list):
        return [entry]
    prov, _, ch = entry.partition("/")
    if ch:
        return [[prov, ch]]
    chans = [c["name"] for c in providers.get(prov, {}).get("channels", [])]
    return [[prov, c] for c in chans] or [[prov]]

ov = cfg.get("overrides")
if isinstance(ov, dict):
    new = {k: [p for e in (v if isinstance(v, list) else [v]) for p in pairs(e)] for k, v in ov.items()}
    if new != ov:
        cfg["overrides"] = new
        tmp = path + ".workers"
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(cfg, f, indent=2, ensure_ascii=False)
            f.write("\n")
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
        print("Converted duet.json overrides to [provider, channel] workers")
PY
}

# install_claude REPO: Claude Code as a dispatcher client (duet serve claude).
# It shares ~/.local/share/duet/duet.json; an override keyed "claude" picks the
# worker provider for every job Claude dispatches.
install_claude() {
  repo="$1"
  command -v claude >/dev/null 2>&1 || { echo "Error: Claude Code CLI 'claude' not found in PATH." >&2; exit 1; }
  [ -f "$HOME/.local/share/duet/duet.json" ] || { echo "Error: configure ~/.local/share/duet/duet.json first (run install.sh antigravity or see docs/worker-config.md)." >&2; exit 1; }
  skill_dir="$HOME/.claude/skills/duet"
  backup_dir="$HOME/.local/share/duet-backups/install-claude-$(date +%Y%m%d-%H%M%S)"
  backup_path "$skill_dir" "$backup_dir" "skill"
  install_binary "$repo" "$backup_dir"
  mkdir -p "$skill_dir/references"
  "$HOME/.local/share/duet/duet" skill claude > "$skill_dir/SKILL.md"
  cp "$repo/skill/go/workers.md" "$skill_dir/references/workers.md"
  cp "$repo/skill/go/handoff.md" "$skill_dir/references/handoff.md"
  claude mcp remove --scope user duet >/dev/null 2>&1 || true
  claude mcp add --scope user duet -- "$HOME/.local/share/duet/duet" serve claude
  "$HOME/.local/bin/duet" doctor
  echo ""
  echo "Duet installed for Claude Code."
  echo "  Skill  : $skill_dir/SKILL.md"
  echo "  MCP    : user scope 'duet' -> duet serve claude"
  if [ -d "$backup_dir" ]; then
    echo "  Backup : $backup_dir"
  fi
  echo "Workers: add \"claude\": [[\"<provider>\", \"<channel>\"]] under overrides in duet.json to choose them; start a new Claude Code session to load duet."
}

install_antigravity() {
  repo="$1"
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

  backup_path "$mcp_cfg" "$backup_dir" "mcp_config.json"
  backup_path "$skill_dir" "$backup_dir" "skill"

  install_binary "$repo" "$backup_dir"
  mkdir -p "$skill_dir/references" "$HOME/.gemini/config"

  "$duet_home/duet" skill > "$skill_dir/SKILL.md"
  cp "$repo/skill/go/workers.md" "$skill_dir/references/workers.md"
  cp "$repo/skill/go/handoff.md" "$skill_dir/references/handoff.md"

  # Create duet.json only when absent (preserve existing user config)
  if [ ! -f "$duet_home/duet.json" ]; then
    CODEX_PATH="$codex_bin" CLAUDE_PATH="$claude_bin" DUET_JSON="$duet_home/duet.json" python3 - <<'PY'
import json, os

codex_cli = os.environ.get("CODEX_PATH", "")
claude_cli = os.environ.get("CLAUDE_PATH", "")
providers = {}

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

if codex_cli:
    default_provider = "codex-primary"
else:
    default_provider = "claude-primary"

cfg = {
    "providers": providers,
    "default_provider": default_provider,
    "coordinator_keep": 200,
}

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
  claude)
    repo=$(find_repo)
    install_claude "$repo"
    ;;
  *)
    echo "Usage: install.sh [antigravity|claude]  (Codex: ask your AI to follow docs/worker-config.md)" >&2
    exit 1
    ;;
esac
