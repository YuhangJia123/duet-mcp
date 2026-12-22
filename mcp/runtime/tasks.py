#!/usr/bin/env python3
"""Worker execution and evidence. Only sealed test data can be retired on acceptance."""
import scratch
from time_management import start_clock,remaining,clock_fields,refresh
import signal, selectors
import fcntl, json, os, re, subprocess, sys, time, uuid
from pathlib import Path
HERE=Path(__file__).resolve().parent
STATE=HERE/'state'
RULES=json.loads((HERE/'policies.json').read_text())

def launch(route,binpath,client=None):
    rule=RULES[route]
    instance=uuid.uuid4().hex
    env=os.environ.copy()
    env.pop('CODEX_MCP_ALLOW_FULL_ACCESS',None)
    env.setdefault('CODEX_MCP_MAX_CONCURRENCY','3')
    probe_dir=env.pop('DUET_PROBE_DIR',None)
    if probe_dir:
        jobs=Path(probe_dir)/route/instance/'jobs'

    else:
        jobs=STATE/route/instance/'jobs'
        if route!='audit' and (STATE/route).is_dir():auto_history(route)
    if rule.get('limit'):
        # A single native codex-mcp process accepts at most 16 concurrent jobs.
        env['CODEX_MCP_MAX_CONCURRENCY']=str(min(16,rule['limit']))
    if route not in ('direct','review','audit'): raise ValueError(route)
    env.update(CODEX_MCP_JOBS_DIR=str(jobs),
               CODEX_MCP_RETENTION='10000',CODEX_BIN=str(HERE/'tasks.py'),
               WORKER_EXEC=str(binpath),WORKER_ROUTE=route,WORKER_INSTANCE=instance)
    if probe_dir:
        env['CODEX_BIN']='/usr/bin/false'  # MCP probes must never start a Worker.
    if route=='audit':
        # An audit bridge owns one ephemeral MCP instance, never a host's index.
        client='astra'
    if client in ('codex','antigravity','astra'):
        import relay
        env['DUET_CLIENT']=client
        sys.exit(relay.serve(client,rule['worker'],instance,env))
    os.execve(HERE/'codex-mcp-time',['codex-mcp'],env)

def acquire(directory,n,block=True):
    directory.mkdir(mode=0o700,parents=True,exist_ok=True)
    while True:
        for i in range(1,n+1):
            f=(directory/str(i)).open('a')
            try:
                fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)
                return i,f
            except BlockingIOError: f.close()
        if not block: return None,None
        time.sleep(.2)

def worker_slots(route,folder,limit):
    """Sol shares one local pool across clients, including nested tests."""
    if RULES[route]['worker']!='sol':
        n,lock=acquire(folder/'slots',limit,block=False)
        return n,lock,None
    local=None
    if route=='audit':
        n,local=acquire(folder/'slots',limit,block=False)
        if not local:return None,None,None
    shared,lock=acquire(STATE/'sol-slots',RULES['direct']['limit'],block=False)
    if not lock:
        if local:local.close()
        return None,None,None
    return (n if local else shared),lock,local


def append(file,**fields):
    with file.open('a') as fd:
        fd.write(json.dumps(dict(fields,at=time.time()),ensure_ascii=False)+'\n')

def record(file):
    r={}
    for line in file.read_bytes().splitlines():
        try:r.update(json.loads(line))
        except ValueError:pass
    r['dir']=str(file.parent)
    return r

def auto_history(route,background=False):
    # Only ephemeral nested audit logs belong exclusively to Duet.
    if route=='audit' and HERE==Path.home()/'.local/share/duet':
        import retention
        try:retention.prune(route,apply=True)
        except (OSError,ValueError):pass

def audit_args(args, outputs):
    # codex-mcp encodes test-only as a write job. Never use the source cwd for it.
    if '-s' in args and args[args.index('-s')+1]=='read-only':
        return args
    if '--approve-for-me' not in args or '--ephemeral' not in args or '--add-dir' in args:
        raise ValueError('unexpected audit sandbox arguments')
    return ['exec','--json','--color','never','-C',str(outputs),'-o',args[args.index('-o')+1],
            '--skip-git-repo-check','--ephemeral','-s','workspace-write',
            '-c','approval_policy="never"','-c','sandbox_workspace_write.network_access=false',
            '-c','sandbox_workspace_write.writable_roots=[]',
            '-c','sandbox_workspace_write.exclude_slash_tmp=true',
            '-c','sandbox_workspace_write.exclude_tmpdir_env_var=true','-']

def dispatch_options(folder, job, client):
    # codex-mcp acknowledges a queued job concurrently with launching it.
    # Match both IDs so a recycled short number cannot supply an old budget.
    path = folder.parent/client/'jobs.json'
    until = time.monotonic()+2
    while True:
        if path.exists():
            for name,row in json.loads(path.read_bytes()).items():
                if row['instance']==folder.name and row['job']==job:
                    return dict(row,short_id=name)
        if time.monotonic()>=until:return {}
        time.sleep(.025)


def activity(item, completed):
    # Store a bounded description, never the command, arguments or its output.
    typ=item.get('type')
    if typ=='file_change':
        names=[Path(x['path']).name for x in item.get('changes',[]) if x.get('path')]
        label='编辑 '+', '.join(names[:3])
    elif typ=='mcp_tool_call':
        label='工具 '+str(item.get('tool',''))
    elif typ=='command_execution':
        cmd=item.get('command','')
        label='运行命令'
        if re.search(r'\b(?:pytest|unittest|ctest|test_[\w.]+\.py)\b',cmd):label='测试'
        elif re.search(r'\b(?:sed|grep|rg|cat|head|tail|find|ls|git (?:show|diff|status))\b',cmd):label='检查'
        files=re.findall(r'(?<![\w.-])([\w.-]+\.(?:py|md|sh|cpp|cu|rs|ts|js|go))\b',cmd)
        if files:label+=' '+', '.join(dict.fromkeys(files[:3]))
        if completed and item.get('exit_code') is not None:
            label+=f" exit={item['exit_code']}"
    else:return None
    return ('已结束 ' if completed else '启动 ')+(' '.join(label.split())[:140])


# The worker inherits the leases. A dead supervisor alone is never proof of exit.
class Run:
    def __init__(self, rec, persistent):
        self.rec, self.persistent = rec, persistent
        self.signal = self.offline = self.error = self.last = None
        self.retries = 0
        self.monitor = False
        self.pending = None
        self.phase=None
        self.wrap_at=None
        self.next_sample = 0
        try:self.limit=max(1,int(os.environ.get('DUET_NETWORK_TIMEOUT_SEC','90')))
        except ValueError:self.limit=90

    def sample(self,force=False):
        if self.pending and (force or time.monotonic()>=self.next_sample):
            append(self.rec,**self.pending)
            self.pending=None
            self.next_sample=time.monotonic()+15

    def interrupt(self, signum, frame):
        self.signal = signum

    def event(self, line):
        try: event=json.loads(line)
        except (ValueError, UnicodeError): return
        if not isinstance(event,dict):return
        kind=event.get('type')
        if kind in ('error','turn.failed'):
            error=event.get('error') or event
            msg=str(error.get('message','') if isinstance(error,dict) else error)
            self.error=re.sub(r'https?://\S+', '<url>', msg)[:300]
            if re.search(r'waiting for network|connection (failed|reset|refused)|error sending request|network is unreachable|dns error|stream disconnected|transport error',msg,re.I):
                if self.offline is None:self.offline=time.monotonic()
                self.retries+=1
                append(self.rec,network_errors=self.retries,last_error=self.error,network_pending=True)
            return
        if kind not in ('thread.started','turn.started','turn.completed','item.started','item.updated','item.completed'):
            return
        if self.offline is not None:
            self.offline=self.error=None
            append(self.rec,network_pending=False)
        self.last=kind
        if self.monitor and kind.startswith('item.'):
            item=event.get('item') or {}
            text=activity(item,kind=='item.completed')
            if text:
                cmd=item.get('command','')
                if item.get('type')=='file_change':
                    self.phase='开发'
                elif self.phase in ('验证','交付') and re.search(r'\bgit (?:status|diff|ls-files|check-ignore)\b',cmd):
                    self.phase='交付'
                elif item.get('tool')=='gpu_test' or text.startswith(('启动 测试','已结束 测试')):
                    self.phase='验证'
                self.pending=dict(activity=text,activity_at=time.time(),phase=self.phase)
                self.sample()
        if kind=='thread.started':
            append(self.rec,thread=event.get('thread_id'),persistent=self.persistent)

    def follow(self,p):
        # Use raw chunks. A partial line, or no further events at all, must not
        # prevent an outstanding network deadline or a shutdown from firing.
        buf=bytearray()
        with selectors.DefaultSelector() as sel:
            sel.register(p.stdout,selectors.EVENT_READ)
            while True:
                self.sample()
                if self.wrap_at and remaining(self.wrap_at)<=0:
                    self.wrap_at=refresh(self.wrap_at,self.rec,self.uid)
                    if remaining(self.wrap_at)>0:continue
                    self.sample(force=True)
                    append(self.rec,soft_stop=True,budget_phase=self.phase,soft_stop_at=time.time())
                    self.wrap_at=None
                if self.signal:
                    return 'INTERRUPTED'
                if self.offline is not None and time.monotonic()-self.offline>=self.limit:
                    return 'NETWORK_ERROR'
                if not sel.select(.2):
                    if p.poll() is not None:break
                    continue
                block=os.read(p.stdout.fileno(),65536)
                if not block:
                    if p.poll() is None:
                        time.sleep(.05)
                        continue
                    break
                buf.extend(block)
                while (pos:=buf.find(b'\n'))>=0:
                    self.event(buf[:pos])
                    del buf[:pos+1]
                try:
                    view=memoryview(block)
                    while view:view=view[os.write(1,view):]
                except BrokenPipeError:
                    return 'INTERRUPTED'
        if buf:self.event(buf)
        if p.returncode==0:return 'SUCCESS'
        if self.signal:return 'INTERRUPTED'
        if self.offline is not None:return 'NETWORK_ERROR'
        return 'INTERRUPTED' if p.returncode<0 else 'FAILED'


def stop_worker(p):
    if p.poll() is not None:return
    # codex-mcp gives each job its own process group. Never signal the host.
    if os.getpgrp()==os.getpid():
        os.killpg(os.getpid(),signal.SIGTERM)
    else:p.terminate()
    try:p.wait(timeout=2)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()


def outcome(row):
    if row.get('status') in ('waiting','running'):return row['status'].upper()
    return row.get('outcome') or {'inspect':'INTERRUPTED','recover':'FAILED',
        'review':'SUCCESS','accepted':'SUCCESS'}.get(row['status'],row['status'].upper())


def report(row):
    name=row.get('short_id',row['job'])
    if row.get('route')=='audit' and 'short_id' not in row:
        name=row.get('audit_id',row['uid'])
    lines=[f"job={name} outcome={outcome(row)} uid={row['uid']}",
           f"cwd={row['cwd']} thread={row.get('thread') or '-'} persistent={row.get('persistent',False)}",
           f"exit={row.get('exit','-')} duration_sec={row.get('duration_sec','-')} network_errors={row.get('network_errors',0)} last_event={row.get('last_event') or '-'}"]
    if row.get('soft_stop'):lines.append('budget reached; check final coverage before resuming')
    if row.get('activity'):lines.append('last_action='+row['activity'])
    if row.get('verdict'):lines.append('audit_verdict='+row['verdict'])
    if row.get('reason'):lines.append('reason='+row['reason'])
    if row.get('network_pending') and row.get('last_error')!=row.get('reason'):
        lines.append('last_network_error='+row.get('last_error',''))
    lines.append('logs='+row['dir'])
    if outcome(row) not in ('SUCCESS','RUNNING','WAITING'):
        lines.append('完成范围与未测项请核对现场及日志。确认原任务停止后再续接。')
    return '\n'.join(lines)


def child(args):
    env=os.environ.copy()
    route=env.pop('WORKER_ROUTE')
    rule=RULES[route]
    instance=env.pop('WORKER_INSTANCE')
    session_lock=(STATE/route/'.sessions.lock').open('a')
    fcntl.flock(session_lock,fcntl.LOCK_SH)
    binary=env.pop('WORKER_EXEC')
    folder=STATE/route/instance
    job=Path(args[args.index('-o')+1]).resolve().parent
    if job.parent!=folder/'jobs' or not re.fullmatch('cx-[0-9]+',job.name):
        raise ValueError('unexpected job output path')
    cwd=Path(args[args.index('-C')+1]).resolve() if '-C' in args else Path.cwd()
    rec=job/'task.jsonl'
    live=rec.open('a')
    fcntl.flock(live,fcntl.LOCK_SH)
    key=uuid.uuid4().hex
    batch=next((p for p in (cwd,*cwd.parents) if (p/'batch.json').is_file() and (p/'snapshot.git').is_dir()),None)
    lease=None
    if batch and batch.parent==scratch.area('batches'):
        lease=scratch.batch_lock(batch)
        if not cwd.is_dir(): raise ValueError('worktree was retired')
    parent=env.get('WORKER_PARENT','')
    client=env.get('DUET_CLIENT','legacy')
    if client not in ('codex','antigravity','legacy') and not (client=='astra' and route=='audit'):
        raise ValueError('unknown client')
    run=Run(rec,route!='audit' and '--ephemeral' not in args)
    run.uid=key
    started=time.monotonic()
    for sig in (signal.SIGTERM,signal.SIGHUP,signal.SIGINT):
        signal.signal(sig,run.interrupt)
    append(rec,uid=key,live_lock=True,client=client,route=route,instance=instance,job=job.name,
           cwd=str(cwd),batch=str(batch) if batch else None,status='waiting',pid=os.getpid(),parent=parent,
           number=(int(job.name[3:])-1)%100+1)
    lock=local_slot=outputs=p=None
    result='INTERRUPTED'
    rc=1
    try:
        run.monitor = True
        parent_gpu=env.pop('DUET_GPU_CONTEXT',None)
        options=dispatch_options(folder,job.name,client) if client!='legacy' else {}
        if options.get('gpu_ids'):
            import gpu
            parent=json.loads(parent_gpu or '{}') if route=='audit' else None
            ids=gpu.grant(options['gpu_ids'],cwd,parent)
            if parent is not None:
                env.setdefault('DUET_PARENT_DEADLINE',str(parent['deadline']))
                if parent.get('clock_file'):env['DUET_PARENT_CLOCK']=parent['clock_file']
            append(rec,gpu_ids=ids)
        if client!='legacy':
            deadline=start_clock(env,route,options,started)
            # Work stops at the budget. Only the MCP hard limit kills a healthy process.
            if options.get('soft_budget'):
                append(rec,soft_budget=True)
            else:
                append(rec,clock_warning='old MCP connection: hard deadline, reconnect')
            append(rec,**clock_fields(options,deadline),
                   effort=env['DUET_EFFORT'],**({'audit_id':options['short_id']} if route=='audit' else {}))
        while not run.signal:
            if options and remaining(deadline)<=0:
                result,run.error='TIMEOUT','deadline while waiting for slot'
                return 1
            n,lock,local_slot=worker_slots(route,folder,int(env['CODEX_MCP_MAX_CONCURRENCY']))
            if lock is not None:break
            time.sleep(.2)
        else:return 1
        slot=rule['prefix']+str(n)
        writable=route=='direct' and 'read-only' not in args and not any('read-only' in a for a in args if 'sandbox' in a)
        project=None
        if writable and cwd.is_dir() and cwd not in (Path('/'),Path.home(),Path('/tmp').resolve()):
            root=scratch.project_dir(cwd)
            if (root/'benchmarks').is_relative_to(cwd):project=root
        outputs=scratch.create(key,route,project)
        env.update(WORKER_PARENT=key,WORKER_SLOT=slot,DUET_TEST_DIR=str(outputs))
        if options.get('gpu_ids'):
            env['DUET_GPU_CONTEXT']=json.dumps(dict(ids=ids,cwd=str(cwd),deadline=deadline,
                clock_file=str(rec) if options.get('time_managed') else None,
                outputs=str(outputs),inode=outputs.stat().st_ino,uid=key,route=route))
        if route=='audit':
            args=audit_args(args,outputs)
            if 'workspace-write' in args:
                env.update(DUET_AUDIT_SOURCE=str(cwd),TMPDIR=str(outputs))
        if options and remaining(deadline)<=0:
            result,run.error='TIMEOUT','deadline before launch'
            return 1
        steer_enabled=bool(options) and route in ('direct','review')
        if steer_enabled:env['DUET_STEER_LOG']=str(rec)
        else:env.pop('DUET_STEER_LOG',None)
        if route=='review' and options.get('time_managed'):env['DUET_PARENT_CLOCK']=str(rec)
        if options:run.wrap_at=deadline
        append(rec,outputs=str(outputs),status='running',slot=slot,started_at=time.time(),steer_enabled=steer_enabled,
               **({'sol_slot':int(Path(lock.name).name)} if rule['worker']=='sol' else {}))
        if run.signal:return 1
        p=subprocess.Popen([binary,*args],stdout=subprocess.PIPE,env=env,
            pass_fds=tuple(fd.fileno() for fd in (lock,local_slot,session_lock,live,lease) if fd))
        append(rec,worker_pid=p.pid)
        result=run.follow(p)
    except (OSError,ValueError,subprocess.SubprocessError) as exc:
        result='FAILED'
        run.error=str(exc)[:300]
    finally:
        if p is not None:
            stop_worker(p)
            rc=p.wait()
            p.stdout.close()
        try:
            if outputs is not None:
                try:append(rec,sealed=scratch.seal(key,route,outputs))
                except (OSError,ValueError) as e:append(rec,retained=str(e))
            run.sample(force=True)
            if result=='SUCCESS':
                final=job/'final.txt'
                head=''
                try:
                    if final.is_file() and not final.is_symlink():
                        with final.open('rb') as fd:head=fd.read(512).decode(errors='replace').strip()
                except OSError as exc:run.error=str(exc)[:300]
                if route=='review' and head:
                    verdicts=set()
                    if final.is_file() and not final.is_symlink():
                        with final.open('rb') as f:
                            for line in f:
                                match=re.fullmatch(rb'VERDICT:\s*(PASS|FAIL|INCOMPLETE|BLOCK)',line.strip().strip(b'*').upper())
                                if match:verdicts.add(match[1].decode())
                    append(rec,verdict=verdicts.pop() if len(verdicts)==1 else 'UNCONFIRMED')
                if not head:
                    result='FAILED'
                    run.error=run.error or 'worker exited without a final response'
                elif re.match(r'^STATUS\s*[:=]\s*PARTIAL\b|^状态[：:]\s*部分完成',head,re.I):
                    result='PARTIAL'
                elif re.match(r'^STATUS\s*[:=]\s*FAILED\b|^状态[：:]\s*失败',head,re.I):
                    result='FAILED'
                    run.error='worker reported failure'
            reason=(f'signal {run.signal}' if result=='INTERRUPTED' and run.signal
                    else run.error or f'worker exit {rc}')
            append(rec,status='review' if result=='SUCCESS' else 'recover',
                   exit=rc,outcome=result,reason=reason if result not in ('SUCCESS','PARTIAL') else '',
                   last_event=run.last,duration_sec=round(time.monotonic()-started,2))
        finally:
            # Unlock after reaping. A surviving Git helper can still hold a duplicate fd.
            for held in (live,session_lock,lock,local_slot,lease):
                if held:
                    fcntl.flock(held,fcntl.LOCK_UN)
                    held.close()
    if HERE==Path.home()/'.local/share/duet' and STATE==HERE/'state':
        auto_history(route,background=True)
    if route=='audit' and result!='SUCCESS':
        print(report(record(rec)),file=sys.stderr,flush=True)
    if result=='NETWORK_ERROR':return 75
    if rc<0:return 128-rc
    return rc if rc or result in ('SUCCESS','PARTIAL') else 1


def active(path,r):
    if not r.get('live_lock'):
        return True  # Unknown legacy liveness. Do not reclaim.
    with path.open() as fd:
        try:fcntl.flock(fd,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError:return True
    return False

def all_records(route):
    rows=[]
    links={}
    for client in ('codex','antigravity','astra'):
        index=STATE/route/client/'jobs.json'
        if index.exists():
            for name,item in json.loads(index.read_text()).items():
                links[client,item['instance'],item['job']]=(name,item.get('replaces'))
    for path in (STATE/route).glob('*/jobs/cx-*/task.jsonl'):
        try:r=record(path)
        except FileNotFoundError:continue
        if 'uid' not in r: continue
        key=(r.get('client'),r.get('instance'),r.get('job'))
        if key in links:
            name,previous=links[key]
            r['short_id']=name
            r['number']=int(name.split('-')[1])
            if previous:r['replaces']=previous
        if r['status'] in ('waiting','running'):
            if not active(path,r): r['status']='inspect'
        rows.append(r)
    return sorted(rows,key=lambda r:r['at'],reverse=True)

def close_predecessors(result,rows):
    failed={r['uid']:r for r in rows if r.get('client')==result.get('client')
            and r['status'] in ('recover','inspect')}
    current=result
    while current.get('replaces') in failed:
        old=failed.pop(current['replaces'])
        path=Path(old['dir'])/'task.jsonl'
        if not path.exists() or active(path,old):break
        latest=record(path)
        if latest.get('status') not in ('recover','waiting','running') or latest.get('uid')!=old['uid']:break
        append(path,status='retired',replaced_by=result['uid'])
        print('retired',old['uid'],'after acceptance of',result['uid'])
        current=old

def cli(args):
    import argparse
    parser=argparse.ArgumentParser()
    parser.add_argument('--client',choices=('codex','antigravity'))
    parser.add_argument('route',choices=list(RULES))
    parser.add_argument('action',choices=['list','show','result','accept','retire','history','files','register'])
    parser.add_argument('uid',nargs='?')
    parser.add_argument('paths',nargs='*')
    a=parser.parse_args(args)
    rows=all_records(a.route)
    if a.client:
        rows=[r for r in rows if r.get('client')==a.client]
    if a.action=='list':
        for r in rows[:20]:
            print(r['uid'],r.get('slot','-'),r.get('client','legacy'),r['instance'][:8],r.get('short_id',r.get('audit_id',r['job'])),r['status'],outcome(r),r['cwd'])
        return
    if a.action=='history':
        import retention
        candidates=dict(jobs=[],threads=[])
        field='jobs' if a.route=='audit' else 'threads'
        candidates[field]=retention.prune(a.route,client=a.client)
        session=Path.home()/'.codex'/'sessions'
        ids=set(candidates['threads'])
        candidates['matched_rollouts']=[str(p) for p in session.glob('**/rollout-*.jsonl')
            if p.stem[-36:] in ids] if ids else []
        print(json.dumps(candidates,indent=2))
        return
    matches=[r for r in rows if r['uid']==a.uid]
    if len(matches)!=1:parser.error('full unique task ID required')
    r=matches[0]
    d=Path(r['dir'])
    if a.action=='result':
        print(report(r))
        final=d/'final.txt'
        if final.is_file() and not final.is_symlink() and r['status'] not in ('waiting','running'):
            print(final.read_text(errors='replace'))
        return
    if a.action=='show': print(json.dumps(r,indent=2,ensure_ascii=False))
    if a.action=='retire':
        if r['status'] not in ('recover','inspect'):parser.error('only failed or interrupted jobs')
        if active(d/'task.jsonl',r):
            parser.error('inspect live worker first')
        append(d/'task.jsonl',status='retired')
        auto_history(a.route)
    if a.action=='accept':
        if r['status'] != 'review': parser.error('accept completed jobs only, retire abandoned failures')

        if 'sealed' in r:
            try:
                result=scratch.clean(r['uid'],a.route,r.get('outputs'))
                print(json.dumps(result,ensure_ascii=False))
                append(d/'task.jsonl',cleanup=result)
            except (OSError,ValueError) as e:print('retained:',e,file=sys.stderr)
        close_predecessors(r,rows)
        append(d/'task.jsonl',status='accepted')
        auto_history(a.route)
    if a.action=='register':
        if not a.paths: parser.error('explicit output files required')
        for name in a.paths:
            if Path(name).is_symlink():parser.error('do not register links')
            p=Path(name).resolve(strict=True)
            if not p.is_file() or not (p.is_relative_to(r['cwd']) or p.is_relative_to(Path('/tmp').resolve())):
                parser.error('register individual test files under task cwd or /tmp')
            append(d/'outputs.jsonl',path=str(p),bytes=p.stat().st_size,mtime=p.stat().st_mtime_ns)
    if a.action=='files':
        if 'outputs' in r:
            outputs=scratch.verify(r['uid'],a.route,r.get('outputs'))
            print(json.dumps(dict(outputs=str(outputs),candidates=list(scratch.scan(outputs))),ensure_ascii=False))
        if (d/'outputs.jsonl').exists():
            for line in (d/'outputs.jsonl').read_text().splitlines():
                item=json.loads(line)
                p=Path(item['path'])
                item['unchanged']=p.is_file() and p.stat().st_mtime_ns==item['mtime'] and p.stat().st_size==item['bytes']
                print(json.dumps(item,ensure_ascii=False))

if __name__=='__main__':
    os.umask(0o077)
    if sys.argv[1:2]==['listen']:
        import relay
        if len(sys.argv)!=3:sys.exit('usage: tasks.py listen <ticket>')
        try:relay.listen(STATE,sys.argv[2])
        except (ValueError,OSError,KeyError) as exc:
            sys.exit(f'Listener stopped: {exc}. Check codex_watch; do not redispatch.')
        sys.exit(0)
    if sys.argv[1:2]==['exec']: sys.exit(child(sys.argv[1:]))
    if sys.argv[1:2] in (['serve'],['ag-backend']):
        route=sys.argv[2]
        if (sys.argv[1]=='serve' and sys.argv[3:]==['antigravity']
                and route in ('direct','review') and not os.environ.get('DUET_PROBE_DIR')):
            import resident
            sys.exit(resident.connect(route))
        launch(route,HERE/(RULES[route]['worker']+'-worker-codex'),sys.argv[3] if len(sys.argv)>3 else None)
    else: cli(sys.argv[1:])
