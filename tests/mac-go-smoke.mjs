import {spawn} from 'node:child_process'
import {readFileSync} from 'node:fs'
import {createInterface} from 'node:readline'
import assert from 'node:assert/strict'
const home = process.env.HOME
const cfg = JSON.parse(readFileSync(home + '/.gemini/config/mcp_config.json'))
for (const legacy of ['sol-worker', 'astra-worker']) assert.ok(!(legacy in cfg.mcpServers))
for (const key of ['duet']) {
  const {command, args, env, enabledTools} = cfg.mcpServers[key]
  assert.equal(command, home + '/.local/share/duet/duet')
  assert.deepEqual(args, ['serve', 'antigravity'])
  const proc = spawn(command, args, {env: {...process.env, ...env}, stdio: ['pipe', 'pipe', 'inherit']})
  const stream = createInterface({input: proc.stdout})[Symbol.asyncIterator]()
  const timer = setTimeout(() => proc.kill(), 15000)
  const send = (method, params, id) => proc.stdin.write(JSON.stringify({jsonrpc: '2.0', method, params, id}) + '\n')
  try {
    send('initialize', {protocolVersion: '2025-06-18', capabilities: {}, clientInfo: {name: 'local-check', version: '2'}}, 1)
    const init = JSON.parse((await stream.next()).value)
    assert.equal(init.result.serverInfo.name, 'duet')
    assert.ok(init.result.serverInfo.version.length > 0, 'empty server version')
    send('notifications/initialized', {})
    send('tools/list', {}, 2)
    const entries = JSON.parse((await stream.next()).value).result.tools
    const tools = entries.map(t => t.name)
    const runTool = entries.find(t => t.name === 'duet_run')
    assert.ok(runTool, 'missing duet_run tool')
    assert.deepEqual(runTool.inputSchema.required.sort(), ['cwd', 'mode', 'prompt'])
    assert.ok('scope' in runTool.inputSchema.properties, 'missing scope property')
    assert.ok('depends_on' in runTool.inputSchema.properties, 'missing depends_on property')
    assert.equal(tools.length, 11)
    assert.deepEqual([...tools].sort(), [...enabledTools].sort())
    console.log(key, init.result.serverInfo.version, tools.length, 'OK')
  } finally {
    clearTimeout(timer)
    proc.stdin.end()
  }
}
