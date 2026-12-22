"""Check the local MCP and the provider separately without launching a Worker."""
import json
import os
from http.client import HTTPSConnection, HTTPException
from urllib.parse import urlsplit
import select
import subprocess
import tempfile
import time
try:
    import tomllib
except ImportError:
    import tomli as tomllib
from pathlib import Path


def config(client,worker):
    home=Path.home()
    if client=='codex':
        servers=tomllib.loads((home/'.codex/config.toml').read_text())['mcp_servers']
    elif client=='antigravity':
        servers=json.loads((home/'.gemini/config/mcp_config.json').read_text())['mcpServers']
    else:raise ValueError(client)
    cfg=servers[worker+'-worker']
    route={'sol':'direct','astra':'review'}[worker]
    if (cfg.get('disabled') or cfg.get('enabled') is False or
        cfg['command']!=str(home/'.local/share/duet/tasks.py') or
        cfg['args']!=['serve',route,client]):raise ValueError('worker unavailable')
    return cfg


def exchange(proc,deadline):
    pending=b''
    def rpc(i,method,**params):
        nonlocal pending
        request=dict(jsonrpc='2.0',method=method,params=params)
        if i:request['id']=i
        proc.stdin.write(json.dumps(request).encode()+b'\n')
        proc.stdin.flush()
        while i:
            while b'\n' not in pending:
                remaining=deadline-time.monotonic()
                if remaining<=0 or not select.select([proc.stdout],[],[],remaining)[0]:raise TimeoutError
                block=os.read(proc.stdout.fileno(),65536)
                if not block:raise EOFError
                pending+=block
            line,_,pending=pending.partition(b'\n')
            msg=json.loads(line)
            if msg.get('id')!=i:continue
            if 'error' in msg or msg['result'].get('isError'):raise ValueError('MCP error')
            return msg['result']

    def call(i,name,**args):
        return rpc(i,'tools/call',name=name,arguments=args)['content'][0]['text']

    rpc(1,'initialize',protocolVersion='2025-03-26',capabilities={},clientInfo=dict(name='duet-probe',version='1'))
    rpc(None,'notifications/initialized')
    names={t['name'] for t in rpc(2,'tools/list')['tools']}
    if not {'codex_list','codex_run','codex_result'}<=names:return False
    return bool(call(3,'codex_list').strip())


def model_check(worker,timeout):
    # Use CLI authentication. No API keys are copied into Duet.
    exe=Path(__file__).resolve().with_name(worker+'-worker-codex')
    with tempfile.TemporaryDirectory() as cwd:
        try:
            p=subprocess.run([exe,'exec','--ephemeral','--skip-git-repo-check','-s','read-only','Reply only OK. Do not call tools.'],
                cwd=cwd,stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,
                timeout=timeout,text=True,env=dict(os.environ,DUET_PROBE_ONLY='1'))
        except subprocess.TimeoutExpired:return False,{}
    return p.returncode==0 and p.stdout.strip()=='OK',{}

def probe(client,worker,live=False,timeout=120):
    try:
        cfg=config(client,worker)
        deadline=time.monotonic()+timeout
        with tempfile.TemporaryDirectory(prefix='duet-probe-') as folder:
            env=dict(os.environ,**cfg.get('env',{}))
            env['DUET_PROBE_DIR']=folder
            with subprocess.Popen([cfg['command'],*cfg['args']],cwd=folder,env=env,
                                  stdin=subprocess.PIPE,stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL,start_new_session=True) as proc:
                try:ready=exchange(proc,min(deadline,time.monotonic()+8))
                finally:
                    proc.stdin.close()
                    try:proc.wait(timeout=2)
                    except subprocess.TimeoutExpired:
                        import signal
                        os.killpg(proc.pid,signal.SIGKILL)
        if not ready or not live:return ready
        remaining=deadline-time.monotonic()
        return remaining>0 and model_check(worker,remaining)[0]
    except (HTTPException,OSError,TypeError,AttributeError,ValueError,KeyError,IndexError,EOFError):
        return False
