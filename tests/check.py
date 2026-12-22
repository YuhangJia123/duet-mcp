import json,subprocess,sys,tempfile,os,select,time,shutil
from pathlib import Path
base=Path(__file__).resolve().parents[1]
installed='--installed' in sys.argv
runtime=Path.home()/'.local/share/duet' if installed else base/'build/runtime'
tools=set(json.loads((base/'contracts/tools.json').read_text()))
def check(role,root,d,live=False):
    route={'sol':'direct','astra':'review','child':'audit'}[role]
    env=dict(os.environ,CODEX_MCP_ALLOW_NON_GIT='1',CODEX_MCP_MAX_CONCURRENCY='3',DUET_CLIENT='antigravity')
    if role=='child':
        cmd=[d/'astra-sol-mcp']
        env.update(WORKER_PARENT='a'*32,DUET_PARENT_DEADLINE='0')
    elif installed:
        cfg=json.loads((Path.home()/'.gemini/config/mcp_config.json').read_text())['mcpServers'][role+'-worker']
        cmd=[cfg['command'],*cfg['args']]
        env.update(cfg['env'])
        assert set(cfg['enabledTools'])==tools
    else:cmd=[d/'tasks.py','ag-backend',route,'antigravity']
    if not live and (role=='child' or not installed):env['DUET_PROBE_DIR']=str(root)
    p=subprocess.Popen(cmd,env=env,cwd=root,stdin=subprocess.PIPE,stdout=subprocess.PIPE,bufsize=0)
    i=0
    def rpc(method,**params):
        nonlocal i
        i+=1
        req=dict(jsonrpc='2.0',method=method,params=params)
        if not method.startswith('notifications/'):req['id']=i
        p.stdin.write(json.dumps(req).encode()+b'\n')
        if 'id' not in req:return
        while True:
            assert select.select([p.stdout],[],[],25)[0],method
            line=p.stdout.readline()
            assert line,method
            msg=json.loads(line)
            if msg.get('id')==i:
                assert 'result' in msg,(method,msg.get('error',{}).get('code'))
                return msg['result']
    def call(name,**args):
        r=rpc('tools/call',name=name,arguments=args)
        assert not r.get('isError'),(name,r['content'][0]['text'][:100])
        return r['content'][0]['text']
    try:
        rpc('initialize',protocolVersion='2025-03-26',capabilities={},clientInfo={'name':'duet-check','version':'1'})
        rpc('notifications/initialized')
        schema={t['name']:t for t in rpc('tools/list')['tools']}
        assert schema.keys()==(tools-{'codex_time','codex_steer'} if role=='child' else tools),schema.keys()
        props=schema['codex_run']['inputSchema']['properties']
        assert 'gpu_ids' not in props
        assert props['timeout_sec']['default']==(300 if role=='child' else 1800)
        if role=='astra':assert props['sandbox']['enum']==['read-only']
        assert call('codex_list').strip()
        print('PASS',role,len(schema),'tools',flush=True)
        if live:
            out=call('codex_run',prompt='Connectivity check only. No tools or file inspection. Reply only OK.' if role=='sol' else 'Connectivity check only. No tools or file inspection. The sole criterion is receiving this message. Reply only VERDICT: PASS.',cwd=str(root),sandbox='read-only',ephemeral=True,timeout_sec=90,reasoning_effort='medium')
            job=out.split()[0].split('=')[1]
            for _ in range(18):
                status=call('codex_watch',jobs=[job],wait_sec=5)
                if 'SUCCESS' in status:break
                if any(x in status for x in ('FAILED','TIMEOUT','NETWORK_ERROR','INTERRUPTED')):break
                time.sleep(.5)
            files=list((d/'state'/route).glob('*/jobs/*/final.txt'))
            print(role,status.split()[:2],len(files),flush=True)
            if not files:
                for f in (d/'state'/route).glob('*/jobs/*/stderr.log'):
                    for line in f.read_text().splitlines():
                        if not any(x in line.lower() for x in ('http','key','token','authorization','bearer')):print(line[:145])
            assert 'SUCCESS' in status and any(('OK' if role=='sol' else 'VERDICT: PASS') in f.read_text() for f in files)
    finally:
        p.stdin.close()
        p.wait(timeout=8)
with tempfile.TemporaryDirectory() as td:
    root=Path(td).resolve()
    d=runtime
    live='--live' in sys.argv
    if live:
        assert not installed
        d=shutil.copytree(runtime,root/'runtime',ignore=shutil.ignore_patterns('state'))
    cwd=root/'empty'
    cwd.mkdir()
    for r in ('child','sol','astra'):check(r,cwd,d,live and r!='child')
