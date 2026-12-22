#!/usr/bin/env python3
"""Run the installed CLI using its own Mac account, with bounded role tools."""
import json,os,sys
from pathlib import Path
from instructions import boundaries,worker_rules
here=Path(__file__).resolve().parent
role=Path(sys.argv[0]).name.split('-')[0]
assert role in ('sol','astra')
env=dict(os.environ,CODEX_HOME=str(Path.home()/'.codex'))
env.pop('CODEX_MCP_ALLOW_FULL_ACCESS',None)
cfg=json.loads((here/'host.json').read_text())
cli=cfg['cli']
probe=env.get('DUET_PROBE_ONLY')=='1'
opts={'model_reasoning_effort':env.get('DUET_EFFORT','medium'),
      'developer_instructions':'Reply only OK. No tools.' if probe else worker_rules(role)}
if cfg.get(role):opts['model']=cfg[role]
if role=='astra' and not probe:
    prefix='mcp_servers.sol_worker.'
    opts[prefix+'command']=str(here/'astra-sol-mcp')
    opts[prefix+'enabled']=True
    opts[prefix+'env_vars']=[k for k in ('WORKER_PARENT','DUET_PARENT_DEADLINE','DUET_PARENT_CLOCK','DUET_GPU_CONTEXT') if k in env]
    opts[prefix+'tool_timeout_sec']=150
args=[cli]
for key,val in opts.items():args.extend(['-c',key+'='+json.dumps(val,ensure_ascii=False)])
args.extend(boundaries(role,str(Path.home())))
args.extend(sys.argv[1:])
os.execve(cli,args,env)
