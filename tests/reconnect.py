import sys,os,tempfile,subprocess,time,select,json,re,shutil,contextlib,threading,runpy
from pathlib import Path
base=Path.home()
D=Path(__file__).resolve().parents[1]/'build/runtime'
sys.path.insert(0,str(D))
import time_management as tm,gpu,scratch,steering,duet_handoff as hand
def run(root,route,client):
    home=root/'home'
    d=home/'.local/share/duet'
    d.mkdir(parents=True)
    for f in D.glob('*.py'):shutil.copy2(f,d)

    shutil.copy2(D/'policies.json',d)
    shutil.copy2(D/'host.json',d)
    p=d/'resident.py'
    p.write_text(p.read_text().replace("    aio.run(main(", "    (HERE/'testpid').write_text(str(os.getpid()))\n    aio.run(main("))
    (d/'codex-mcp-time').symlink_to(D/'codex-mcp-time')
    p=d/'scratch.py'
    p.write_text(re.sub('^ROOT=.*$',f"ROOT=Path({str(root/'scratch')!r})",p.read_text(),flags=re.M))
    exe=d/('sol-worker-codex' if route=='direct' else 'astra-worker-codex')
    exe.parent.mkdir(parents=True,exist_ok=True)
    exe.write_text('#!'+sys.executable+'\n'+"""import os,sys,time,json
from pathlib import Path
sys.stdin.read()
print(json.dumps(dict(type='turn.started')),flush=True)
for _ in range(400):
    if Path('finish').exists():break
    time.sleep(.05)
Path(sys.argv[sys.argv.index('-o')+1]).write_text('OK')
print(json.dumps(dict(type='turn.completed')),flush=True)
""")
    exe.chmod(0o700)
    env=dict(HOME=str(home),PATH='/usr/bin:/bin',LANG='C',PYTHONUTF8='1',CODEX_MCP_ALLOW_NON_GIT='1',CODEX_MCP_MAX_CONCURRENCY='4',CODEX_MCP_ROOT=str(root))
    proc=subprocess.Popen([d/'tasks.py','serve',route,client],cwd=root,env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,bufsize=0)
    count=0
    def rpc(method,**params):
        nonlocal count
        count+=1
        req=dict(jsonrpc='2.0',method=method,params=params)
        if not method.startswith('notifications/'):req['id']=count
        proc.stdin.write(json.dumps(req).encode()+b'\n')
        if not 'id' in req:return
        while True:
            assert select.select([proc.stdout],[],[],8)[0],method
            s=proc.stdout.readline()
            assert s,proc.poll()
            msg=json.loads(s)
            if msg.get('id')==count:
                assert 'result' in msg,msg
                return msg['result']
    def call(name,bad=False,**kwargs):
        r=rpc('tools/call',name=name,arguments=kwargs)
        text=r['content'][0]['text']
        assert bool(r.get('isError'))==bad,(name,text)
        return text
    def watch(job):return call('codex_watch',jobs=[job],wait_sec=0)
    def start(t):
        cwd=root/('cwd'+str(count))
        cwd.mkdir()
        opt={} if t is None else dict(timeout_sec=t)
        out=call('codex_run',prompt='test',cwd=str(cwd),sandbox='read-only',**opt)
        assert 'timeout=' not in out and 'budget=' not in out,out
        job=out.split()[0].split('=')[1]
        for i in range(50):
            info=watch(job)
            if ' RUNNING ' in info:break
            time.sleep(.05)
        else:raise AssertionError(info)
        uid=re.search(r'uid=(\w+)',info)[1]
        idx=json.loads((d/'state'/route/client/'jobs.json').read_bytes())[job]
        log=d/'state'/route/idx['instance']/'jobs'/idx['job']/'task.jsonl'
        assert idx['timeout_sec']==(1800 if t is None else t),info
        print(client,route,t,info)
        return job,uid,log
    def hook(log,uid,deadline):
        e=dict(env,DUET_DEADLINE=str(deadline),DUET_STEER_LOG=str(log),WORKER_PARENT=uid)
        return subprocess.check_output([sys.executable,'-I','-B',d/'instructions.py','--clock'],env=e,input=b'{"hook_event_name":"PreToolUse","tool_name":"exec_command"}')
    cmd=proc.args
    def reopen():
        nonlocal proc,count
        proc=subprocess.Popen(cmd,cwd=root,env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,bufsize=0)
        count=0
        init=rpc('initialize',protocolVersion='2025-03-26',capabilities={},clientInfo=dict(name='test',version='1'))
        assert u in init['instructions'],init
        rpc('notifications/initialized')
        assert 'codex_time' in {t['name'] for t in rpc('tools/list')['tools']}
    try:
        rpc('initialize',protocolVersion='2025-03-26',capabilities={},clientInfo=dict(name='test',version='1'))
        rpc('notifications/initialized')
        schema={t['name']:t for t in rpc('tools/list')['tools']}
        assert 'codex_time' in schema
        assert 'Use 0 only' in schema['codex_run']['inputSchema']['properties']['timeout_sec']['description']
        j,u,p=start(None)
        with steering.journal(p) as (state,_):
            pid=state['pid']
            cwd=Path(state['cwd'])
        proc.kill()
        proc.wait(timeout=5)
        time.sleep(.6)
        os.kill(pid,0)
        reopen()
        assert u in watch(j) and 'RUNNING' in watch(j)
        gate=d/'state'/route/client/'listeners'/j
        assert gate.exists()
        import fcntl
        with gate.open('a') as f:
            try:fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError:pass
            else:raise AssertionError('no recovered listener')
        assert j in call('codex_list') and 'previous' not in call('codex_list')
        print(call('codex_time',job=j,uid=u,add_sec=1800))
        assert 'remaining=35' in watch(j) or 'remaining=3600' in watch(j)
        old=proc
        reopen()
        proc.stdin.write((json.dumps(dict(jsonrpc='2.0',id=555,method='tools/call',params=dict(name='codex_watch',arguments=dict(jobs=[j],wait_sec=3))))+'\n').encode())
        time.sleep(.2)
        proc,other=old,proc
        count=554
        assert j in call('codex_list') and count==555
        other.stdin.close()
        other.wait(timeout=5)
        call('codex_cancel',job=j)
        time.sleep(1)
        call('codex_list')
        assert 'CANCELLED' in watch(j),watch(j)
        j,u,p=start(18000)
        with steering.journal(p) as (state,_):assert state['hard_budget_sec']==18000
        call('codex_cancel',job=j)
        time.sleep(.6)
        j,u,p=start(0)
        ticket=j+'@'+str(json.loads((d/'state'/route/client/'jobs.json').read_bytes())[j]['created'])
        readers=[subprocess.Popen([d/'tasks.py','listen',ticket],env=env,stdout=subprocess.PIPE) for _ in range(2)]
        time.sleep(.5)
        assert all(r.poll() is None for r in readers)
        with steering.journal(p) as (state,_):cwd=Path(state['cwd'])
        proc.stdin.close()
        proc.wait(timeout=5)
        (cwd/'finish').touch()
        time.sleep(1.5)
        reopen()
        for reader in readers:
            output=reader.communicate(timeout=6)[0].decode()
            assert u in output and 'SUCCESS' in output,output
        assert u in (d/'state'/route/client/'listeners'/(j+'.json')).read_text()
        print(watch(j))
        assert 'SUCCESS' in watch(j) and u in watch(j)
        result=call('codex_result',job=j,wait_sec=0)
        assert 'OK' in result,result
        assert len(json.loads((d/'state'/route/client/'jobs.json').read_bytes()))==3
        print('PASS',route,'kill, EOF, concurrent id, extend, cancel, offline success, no replay')
    finally:
        if proc.poll() is None:
            proc.stdin.close()
            proc.wait(timeout=5)
        if (d/'testpid').exists():
            pid=int((d/'testpid').read_text())
            if str(d/'resident.py') in subprocess.getoutput(f'ps -p {pid} -o command=') and os.getpgid(pid)==pid:
                os.killpg(pid,15)
                time.sleep(.5)
        for file in d.glob('state/*/*/resident.log'):print(file.read_text()[-1000:])
for route in ('direct','review'):
    with tempfile.TemporaryDirectory() as td:run(Path(td),route,'antigravity')
