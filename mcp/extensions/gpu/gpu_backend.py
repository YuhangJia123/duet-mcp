"""Worker-local GPU test MCP. The dispatcher's grant is fixed for the job."""
import contextlib
import fcntl
import itertools
import json
import math
import os
from pathlib import Path
import re
import selectors
import signal
import subprocess
import sys
import threading
import time
import uuid

HERE = Path(__file__).resolve().parent
cfg = json.loads((HERE/'host.json').read_text()).get('gpu') or {}
PROJECTS = Path(cfg.get('projects',''))
RUNNER = Path(cfg.get('runner',''))
SMI = '/usr/bin/nvidia-smi'
def available():
    return (sys.platform=='linux' and Path(SMI).is_file() and PROJECTS.is_absolute()
            and PROJECTS.is_dir() and RUNNER.is_absolute() and RUNNER.is_file()
            and os.access(RUNNER,os.X_OK) and bool(cfg.get('allow')) and bool(cfg.get('python')))
IDS = dict(type='array', items=dict(type='integer', minimum=0, maximum=3),
           uniqueItems=True, maxItems=4,
           description='Physical GPU allowlist for this job only. Use only caller-authorized cards. Omit for no GPU.')


def grant(ids, cwd, parent=None):
    if not isinstance(ids, list) or any(type(i) is not int or i not in range(4) for i in ids) or len(set(ids)) != len(ids):
        raise ValueError('gpu_ids must be distinct physical GPU numbers 0..3')
    if not ids:
        return []
    path = Path(cwd)
    if not path.is_absolute():
        raise ValueError('GPU tests require absolute project cwd')
    parts = path.resolve(strict=True).relative_to(PROJECTS).parts
    if not parts or parts[0].startswith('.'):
        raise ValueError('GPU tests require a project subdirectory')
    if not available() or not set(ids) <= set(cfg['allow'].get(parts[0],[])):
        raise ValueError('GPU grant unavailable for this project')
    if parent is not None:
        if not set(ids) <= set(parent.get('ids', [])) or not path.resolve().is_relative_to(PROJECTS/Path(parent['cwd']).relative_to(PROJECTS).parts[0]):
            raise ValueError('GPU grant exceeds parent scope')
    interpreter=Path(cfg.get('python',{}).get(parts[0],''))
    if not interpreter.is_absolute() or not interpreter.is_file() or not os.access(interpreter,os.X_OK):
        raise ValueError('No project interpreter configured')
    return ids


def flags():
    if not os.environ.get('DUET_GPU_CONTEXT'):
        return []
    from time_management import MAX_SECONDS
    ctx = json.loads(os.environ['DUET_GPU_CONTEXT'])
    deadline = ctx['deadline']
    # Leave time for cleanup and the MCP reply after the job's remaining budget.
    # Transport setting is immutable. The running test enforces its live limits.
    wait_sec = MAX_SECONDS if ctx.get('clock_file') or not deadline else max(1, math.ceil(deadline - time.monotonic())) + 15
    cfg = dict(command=sys.executable, args=['-I','-B',str(HERE/'gpu_backend.py')],
               env_vars=['DUET_GPU_CONTEXT'], enabled=True, tool_timeout_sec=wait_sec,
               **{'tools.gpu_test.approval_mode':'approve'})
    return [arg for key,val in cfg.items() for arg in ('-c','mcp_servers.duet_gpu.'+key+'='+json.dumps(val))]


def inventory():
    def query(fields):
        return subprocess.check_output([SMI,'--query-'+fields,'--format=csv,noheader,nounits'],
            text=True, timeout=3, stderr=subprocess.STDOUT, env={'PATH':'/usr/bin:/bin'}).splitlines()
    minors = {}
    for path in Path('/proc/driver/nvidia/gpus').glob('*/information'):
        fields = dict(line.split(':',1) for line in path.read_text().splitlines() if ':' in line)
        minors[fields['GPU UUID'].strip()] = fields['Device Minor'].strip()
    rows = query('gpu=index,uuid,memory.used,utilization.gpu')
    busy = set(query('compute-apps=gpu_uuid'))
    free = {}
    for row in rows:
        index, card, mem, util = (x.strip() for x in row.split(','))
        minor = minors.get(card,'')
        if (card.startswith('GPU-') and card not in busy and mem.isdecimal() and int(mem)<=32
                and util=='0' and minor.isdecimal()):
            free[int(index)] = int(minor)
    return free


@contextlib.contextmanager
def acquire(ids, count):
    import scratch
    root = scratch.private(scratch.ROOT)
    for group in itertools.combinations(ids, count):
        with contextlib.ExitStack() as stack:
            try:
                for i in sorted(group):
                    fd = stack.enter_context(open(root/f'gpu-{i}.lock','a',opener=lambda p,f:os.open(p,f|os.O_NOFOLLOW,0o600)))
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                continue
            free = inventory()
            if all(i in free for i in group):
                yield group, [free[i] for i in group]
                return
    raise ValueError('GPU_BUSY: no idle authorized set; no test started')


def validate(ctx, args):
    if not isinstance(args,dict) or set(args)-{'args','gpu_ids','count','timeout_sec'}:
        raise ValueError('invalid gpu_test arguments')
    argv = args.get('args')
    ids = grant(args.get('gpu_ids',ctx['ids']),ctx['cwd'],ctx)
    count = args.get('count',1)
    limit = args.get('timeout_sec')
    if type(count)!=int or count not in (1,2) or count>len(ids):
        raise ValueError('count must be 1 or 2 within the job grant')
    if 'timeout_sec' in args and (type(limit)!=int or limit<1):
        raise ValueError('timeout_sec must be a positive integer')
    if not isinstance(argv,list) or not argv or not all(isinstance(a,str) and '\x00' not in a for a in argv):
        raise ValueError('args must be a Python argument vector')
    return ids,count,limit,argv


def execute(ctx, args, cancel):
    import scratch
    ids,count,limit,argv = validate(ctx,args)
    now = time.monotonic()
    from time_management import refresh,remaining
    deadline = ctx['deadline']
    def expired():
        nonlocal deadline
        if limit is not None and time.monotonic()-now>=limit:return True
        if remaining(deadline)<=0:
            deadline=refresh(deadline,ctx.get('clock_file'),ctx['uid'])
        return remaining(deadline)<=0
    if expired():
        raise ValueError('worker deadline reached')
    root = scratch.verify(ctx['uid'],ctx['route'],ctx['outputs'])
    if root.stat().st_ino != ctx['inode']:
        raise ValueError('output directory replaced')
    with acquire(ids,count) as (cards,minors):
        if cancel.is_set() or expired():
            raise ValueError('cancelled or expired before GPU start')
        out = root/('gpu-'+uuid.uuid4().hex)
        cmd = [RUNNER,'gpu:'+','.join(map(str,minors)),'--worker-readonly',str(out),str(ctx['inode']),*argv]
        project=Path(ctx['cwd']).resolve().relative_to(PROJECTS).parts[0]
        runner_env={'PATH':'/usr/bin:/bin','DUET_PROJECT_PYTHON':cfg['python'][project],
                    'DUET_PYTHON_LAUNCHER':str(HERE/'project-python')}
        started = time.monotonic()
        with subprocess.Popen(cmd,cwd=ctx['cwd'],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT,env=runner_env,start_new_session=True) as proc:
            tail = bytearray()
            status = None
            total = 0
            try:
                with selectors.DefaultSelector() as ready:
                    ready.register(proc.stdout,selectors.EVENT_READ)
                    while True:
                        if cancel.is_set() or expired():
                            status = 'CANCELLED' if cancel.is_set() else 'TIMEOUT'
                            break
                        if not ready.select(.1):
                            continue
                        chunk = os.read(proc.stdout.fileno(),65536)
                        if not chunk:
                            if proc.poll() is not None:break
                            cancel.wait(.05)
                            continue
                        total += len(chunk)
                        tail.extend(chunk)
                        if len(tail)>8192:del tail[:-8192]
            finally:
                # The runner starts Python as a child. Stop the whole test
                # group on timeout/cancellation before releasing the card lock.
                if proc.poll() is None:
                    with contextlib.suppress(ProcessLookupError):
                        os.killpg(proc.pid,signal.SIGKILL)
                rc = proc.wait()
        status = status or ('OK' if rc==0 else 'FAILED')
        header = f'GPU {",".join(map(str,cards))} {status} exit={rc} elapsed={time.monotonic()-started:.2f}s'
        text = header+'\noutputs='+str(out)+'\n'
        if total>len(tail):text+='[last 8192 bytes]\n'
        return text+tail.decode(errors='replace'),status!='OK'


def serve(ctx):
    output = threading.Lock()
    active = {}
    tool = dict(name='gpu_test',description=f"Run Python in the job cwd on idle physical GPUs from {ctx['ids']}. "
        "Logical IDs start at 0 in returned order. Read-only project, no network. Write only to $DUET_TEST_DIR. Returns output tail.",
        inputSchema=dict(type='object',required=['args'],additionalProperties=False,properties={
            'args':dict(type='array',minItems=1,items=dict(type='string'),description='Python args e.g. ["-m","unittest","test_example"]'),
            'gpu_ids':dict(IDS,description='Optional ordered subset of this job grant.'),
            'count':dict(type='integer',enum=[1,2],default=1),
            'timeout_sec':dict(type='integer',minimum=1,description='Optional seconds. Omit to use the remaining Worker budget. Cannot extend the job deadline.')}))
    def reply(i,**fields):
        with output:
            print(json.dumps(dict(jsonrpc='2.0',id=i,**fields)),flush=True)
    def call(i,args,cancel):
        try:
            text,err = execute(ctx,args,cancel)
        except Exception as exc:
            text,err = str(exc),True
        finally:
            active.pop(i,None)
        reply(i,result=dict(isError=err,content=[dict(type='text',text=text)]))
    def stop(*_):
        for event in list(active.values()):event.set()
    def terminate(*_):
        stop()
        raise SystemExit
    signal.signal(signal.SIGTERM,terminate)
    signal.signal(signal.SIGINT,terminate)
    try:
        for line in sys.stdin:
            msg = json.loads(line)
            i,method,p = msg.get('id'),msg.get('method'),msg.get('params',{})
            if method=='notifications/cancelled':
                event = active.get(p.get('requestId'))
                if event:event.set()
            elif i is None:continue
            elif method=='initialize':
                reply(i,result=dict(protocolVersion=p['protocolVersion'],capabilities=dict(tools={}),
                                    serverInfo=dict(name='duet_gpu',version='1')))
            elif method=='tools/list':reply(i,result=dict(tools=[tool]))
            elif method=='ping':reply(i,result={})
            elif method=='tools/call' and p.get('name')=='gpu_test':
                if active:
                    reply(i,result=dict(isError=True,content=[dict(type='text',text='GPU test already running')]))
                    continue
                cancel = active[i] = threading.Event()
                threading.Thread(target=call,args=(i,p.get('arguments',{}),cancel)).start()
            else:reply(i,error=dict(code=-32601,message='unknown method or tool'))
    finally:
        stop()


if __name__=='__main__':
    sys.path.insert(0,str(HERE))
    if not available():sys.exit('No authorized GPU runner')
    serve(json.loads(os.environ['DUET_GPU_CONTEXT']))
