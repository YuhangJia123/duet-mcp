#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
case "$(uname -sm)" in
"Darwin arm64") arch=arm64;;
"Darwin x86_64") arch=amd64;;
*) echo "Mac upgrade only"; exit 1;;
esac
D="$HOME/.local/share/duet"
G="$HOME/.gemini/config"
C="$G/mcp_config.json"
S="$G/skills/duet"
bin="$PWD/build/go/duet-darwin-$arch"
test -x "$bin"
test -f "$D/duet.json"
test "$(readlink "$HOME/.local/bin/duet")" = "$D/duet"
B=$(mktemp -d "$HOME/.local/share/duet-backups/go.XXXXXXXX")
echo "backup=$B"
cp -p "$C" "$B/mcp_config.json"
cp -p "$D/duet" "$D/duet.json" "$B/"
if [ -d "$S" ]; then cp -R "$S" "$B/skill"; fi
N="$HOME/.codex/skills/duet"
if [ -d "$N" ]; then cp -R "$N" "$B/codex"; fi
# An override is a list of workers, each ["provider","channel"] (["provider"]
# without channels); older string forms are rewritten, a bare provider becoming
# all of its channels in order.
jq '.providers as $p |
def pairs: if type == "array" then [.]
  else (split("/")) as $s |
    if ($s | length) > 1 then [[$s[0], ($s[1:] | join("/"))]]
    else ([($p[$s[0]].channels // [])[] | [$s[0], .name]]) as $c | if ($c | length) > 0 then $c else [[$s[0]]] end end
  end;
if has("overrides") then .overrides |= map_values([(if type == "array" then .[] else . end) | pairs[]]) else . end' "$B/duet.json" > "$B/duet.json.new"
chmod 600 "$B/duet.json.new"
mv -f "$B/duet.json.new" "$D/duet.json"
"$bin" doctor || { cp -p "$B/duet.json" "$D/duet.json"; exit 1; }
jq -e --arg bin "$D/duet" '
[.mcpServers["sol-worker","astra-worker","duet"] | select(.!=null)] |
(length>0 and all(.command==$bin))' "$C" >/dev/null
jq --arg bin "$D/duet" --slurpfile tools contracts/tools.json '
(.mcpServers.duet // .mcpServers["astra-worker"]) as $prev |
del(.mcpServers["sol-worker","astra-worker"]) |
.mcpServers.duet = ($prev + {
  command: $bin,
  args: ["serve", "antigravity"],
  env: (($prev.env // {}) | del(.CODEX_MCP_MAX_CONCURRENCY)),
  enabledTools: $tools[0]
})' "$B/mcp_config.json" > "$B/config.new"
"$bin" skill > "$B/skill.new"
replace_file(){
 stage=$(mktemp "$2.XXXXXXXX")
 cp "$1" "$stage"
 chmod "$3" "$stage"
 mv -f "$stage" "$2"
}
rollback(){
 replace_file "$B/duet.json" "$D/duet.json" 600
 replace_file "$B/mcp_config.json" "$C" 600
 replace_file "$B/duet" "$D/duet" 700
 if [ -f "$B/codex/SKILL.md" ]; then replace_file "$B/codex/SKILL.md" "$N/SKILL.md" 600; fi
 if [ -d "$B/skill" ]; then cp -R "$B/skill/." "$S/"; fi
}
cmp "$B/mcp_config.json" "$C"
trap 'rollback' EXIT
mkdir -p "$S/references"
replace_file "$bin" "$D/duet" 700
# Codex shares the single MCP Skill; refresh it only where Codex was already wired to Duet.
if [ -d "$N" ]; then replace_file "$B/skill.new" "$N/SKILL.md" 600; fi
replace_file "$B/skill.new" "$S/SKILL.md" 600
for f in workers handoff; do replace_file "skill/go/$f.md" "$S/references/$f.md" 600; done

cmp "$B/mcp_config.json" "$C"
replace_file "$B/config.new" "$C" 600
"$HOME/.local/bin/duet" doctor
node tests/mac-go-smoke.mjs
trap - EXIT
