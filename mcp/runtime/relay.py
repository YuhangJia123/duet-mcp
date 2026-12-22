"""Translate MCP job identifiers and recover local results across connections."""
import contextlib
import steering
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import time
import time_management as clocks
from time_management import DEFAULT_BUDGET,HARD_LIMIT,work_budget,clock_text


WORKER_TIME_HELP = ('Omit for 30 minutes. For a requested duration, pass seconds. '
                    'Use 0 only when the user requests unlimited time for this job. '
                    'Use codex_time for requested extensions.')

SUMMARY_SECTIONS = {
    'changes': '文件变更', 'tests': '验证', 'errors': '异常',
    'findings': '审计发现', 'pending': '待办', 'report': '交付说明',
}
SUMMARY_TOOL = dict(name='codex_summary',
    description='Local summary and links. since=cursor for updates; evidence=E12 for link only.',
    inputSchema=dict(type='object',required=['job'],additionalProperties=False,properties={
        'job':dict(type='string',description='Job ID on this service'),
        'uid':dict(type='string',description='Verify full task UID against reuse'),
        'section':dict(type='string',enum=['all',*SUMMARY_SECTIONS],default='all'),
        'since':dict(type='integer',minimum=0,description='Last events.jsonl line already read'),
        'evidence':dict(type='string',pattern='^E[1-9][0-9]*$',description='Link only')}))


def test_result(output):
    """Only summarize recognizable statistics. An exit code alone is not a pass count."""
    tail=output[-8192:]
    unit=re.search(r'(?m)^Ran (\d+) tests? in [^\n]+\s+(OK|FAILED)(?: \(([\w=, ]+)\))?\s*$',tail)
    if unit:
        return 'unittest '+unit[1]+' 项 '+unit[2]+(' '+unit[3] if unit[3] else '')
    pytest=re.search(r'(?m)^=* *(?:\d+ (?:passed|failed|skipped|errors?|xfailed|xpassed|deselected|warnings?),? )+in [\d.]+s[^\n]*$',tail)
    if pytest:
        return 'pytest '+', '.join(re.findall(r'\d+ [a-z]+',pytest[0].split(' in ')[0]))
    return None


def report_entries(text):
    """Worker-authored semantic tags. Do not infer severity or origin from a diff."""
    tags={'完成':'report','变更':'changes','验证':'tests','未完成':'pending','未测':'pending',
          '本步回归':'findings','验收缺口':'findings','历史缺口':'findings','后续步骤':'findings'}
    for i,line in enumerate(text.splitlines(),1):
        line=line.strip().strip('*').strip()
        m=re.match(r'^[- ]*【([^】]+)】\s*(.+)',line)
        if m and m[1] in tags:
            yield tags[m[1]],i,line
        elif re.match(r'^[-|*\s]*P[0-3]\b',line):
            yield 'findings',i,line


def timeout_phase(rec):
    # Last observable work, never evidence of acceptance.
    action=rec.get('activity','')
    if not rec.get('started_at') and not action:return '未知'
    if rec.get('phase'):return rec['phase']
    if '编辑 ' in action:return '开发'
    if '测试' in action or 'gpu_test' in action:return '验证'
    if rec.get('route')=='review':return '审计'
    return '未知'


def summarize(rec, section='all', since=0, evidence=None):
    from tasks import outcome
    if section!='all' and section not in SUMMARY_SECTIONS:raise ValueError('unknown section')
    if type(since)!=int or since<0:raise ValueError('since must be a nonnegative event line')
    if evidence is not None and (not isinstance(evidence,str) or not re.fullmatch('E[1-9][0-9]*',evidence)):
        raise ValueError('expected event ID such as E12')
    d=Path(rec['dir'])
    files={f:d/f for f in ('task.jsonl','events.jsonl','final.txt','stderr.log')
           if (d/f).is_file() and not (d/f).is_symlink() and (d/f).stat().st_size}
    def link(f,label,n=None):
        return '['+label+']('+files[f].as_uri()+(f'#L{n}' if n else '')+')'
    def clean(value):
        # Semantic text only. Do not expand Worker-supplied links.
        text=re.sub(r'\[([^\]]*)\]\([^)]+\)',r'\1',str(value))
        text=re.sub(r'(?i)(?:https?|file)://\S+','[链接]',text)
        text=' '.join(text.replace('**','').split()).lstrip('- ')
        return text if len(text)<=110 else text[:109]+'…'
    code=outcome(rec)
    live=code in ('WAITING','RUNNING')
    entries={k:[] for k in SUMMARY_SECTIONS}
    paths={}
    pending=[]
    cursor=bad=0
    if 'events.jsonl' in files:
        with files['events.jsonl'].open('rb') as events:
            for num,line in enumerate(events,1):
                if not line.endswith(b'\n') and live:break
                cursor=num
                if evidence:
                    if evidence==f'E{num}':return link('events.jsonl',evidence,num)
                    continue
                if num<=since or section in ('report','findings') or (section=='pending' and code!='TIMEOUT'):continue
                try:event=json.loads(line)
                except (ValueError,UnicodeError):
                    bad+=1
                    continue
                if not isinstance(event,dict):continue
                kind=event.get('type')
                item=event.get('item')
                if kind in ('turn.failed','error'):
                    entries['errors'].append(f'E{num} {kind}')
                if not isinstance(item,dict) or kind!='item.completed':continue
                typ=item.get('type')
                if typ=='agent_message' and code=='TIMEOUT':
                    # Only explicit pending tags from the latest progress note.
                    text=item.get('text') or ''
                    if text.strip():
                        pending=[f'E{num} {clean(t)}' for k,_,t in report_entries(text) if k=='pending']
                elif typ=='file_change' and item.get('status')!='failed':
                    for change in item.get('changes') or []:
                        if not isinstance(change,dict) or not change.get('path'):continue
                        path=Path(str(change['path']))
                        if path.is_relative_to(rec['cwd']):path=path.relative_to(rec['cwd'])
                        paths[str(path)]=f'E{num} {change.get("kind","change")} {clean(path)}'
                elif typ=='mcp_tool_call' and item.get('tool')=='gpu_test':
                    content=(item.get('result') or {}).get('content') or [{}]
                    line=str(content[0].get('text','')).partition('\n')[0]
                    ok=re.fullmatch(r'GPU [0-3](?:,[0-3])? OK exit=0 elapsed=[0-9.]+s',line)
                    key='tests' if ok else 'errors'
                    entries[key].append(f'E{num} '+(clean(line) if line.startswith(('GPU ','GPU_BUSY')) else 'GPU 测试未确认'))
                elif typ=='command_execution':
                    cmd=str(item.get('command',''))
                    exit_code=item.get('exit_code')
                    if code=='TIMEOUT' or rec.get('soft_stop') or re.search(r'\b(?:pytest|unittest|ctest|cargo test|npm test|go test|test_[\w.]+\.py)\b',cmd):
                        stats=test_result(str(item.get('aggregated_output','')))
                        if stats:entries['tests'].append(f'E{num} {stats} exit={exit_code}')
                    if exit_code not in (None,0):
                        entries['errors'].append(f'E{num} 命令退出码 {exit_code}')
                elif item.get('status')=='failed' or (typ=='error' and 'unrecognized configuration setting' not in str(item.get('message',''))):
                    entries['errors'].append(f'E{num} {typ} 异常')
    if evidence:raise ValueError('event not available')
    if since>cursor:raise ValueError('cursor exceeds event log; check the job UID')
    entries['changes'].extend(paths.values())
    patch_failures=[]
    if not since and 'stderr.log' in files and section in ('all','errors'):
        with files['stderr.log'].open('rb') as errors:
            for n,line in enumerate(errors,1):
                if b'apply_patch verification failed' in line:patch_failures.append(n)
        if patch_failures:entries['errors'].append(f'补丁匹配失败 {len(patch_failures)} 次')
    header=[rec['short_id'],code,'uid='+rec['uid'],f'cursor={cursor}']
    if 'duration_sec' in rec:header.append(f"{rec['duration_sec']}s")
    remaining=clock_text(rec,code)
    if remaining:header.append(remaining)
    if rec.get('steer_sent'):header.append(steering.status(rec))
    if rec.get('clock_warning'):header.append(rec['clock_warning'])
    if not live and (rec.get('soft_stop') or code=='TIMEOUT'):
        phase=rec.get('budget_phase') or timeout_phase(rec)
        header.append(f'已到预算，阶段(推断)={phase}')
        if rec.get('persistent') and rec.get('thread'):header.append('thread_id='+rec['thread'])
        if code=='TIMEOUT' and not since:
            entries['pending'].extend(pending or ['未记录明确缺口，按验收项核对'])
    report=''
    if not live and 'final.txt' in files:
        with files['final.txt'].open('rb') as f:report=f.read(131072).decode(errors='replace')
    if rec.get('route')=='review':
        v=rec.get('verdict')
        if not v and report and code=='SUCCESS':
            found=set(re.findall(r'(?im)^\s*VERDICT:\s*(PASS|FAIL|BLOCK|INCOMPLETE)\s*$',report.upper()))
            if len(found)==1:v=found.pop()
        header.append('audit_verdict='+(v or 'UNCONFIRMED'))
    # final.txt may contain the last interim message on timeout. Never promote it.
    if code in ('SUCCESS','PARTIAL') and report and not since:
        for key,num,text in report_entries(report):
            entries[key].append(f'F{num} {clean(text)}')
    if bad:header.append(f'{bad} 条日志无法解析')
    if 'events.jsonl' not in files:header.append('暂无事件日志')
    lines=[' '.join(header)]
    if (live or code=='TIMEOUT' or rec.get('soft_stop')) and rec.get('activity'):lines.append('最近动作 '+clean(rec['activity']))
    if code not in ('SUCCESS','WAITING','RUNNING'):
        lines.append('交付未确认，按记录核对落盘改动和未测项。')
    if since:
        if since==cursor:
            return '\n'.join([*lines,'暂无新事件'])
        lines.append(f'E{since+1}–E{cursor}')
    first_detail=len(lines)
    for key,title in SUMMARY_SECTIONS.items():
        if section not in ('all',key):continue
        rows=entries[key]
        if not rows:
            if section==key:lines.append(title+'未记录，不能据此判断通过或完成。')
            continue
        limit=12 if section==key else (5 if key in ('changes','findings') else 3)
        sample=rows[:limit] if key=='findings' else rows[-limit:]
        sep='\n  ' if key=='findings' else ' / '
        lines.append(title+('\n  ' if key=='findings' else ' · ')+sep.join(sample)+(f' （共 {len(rows)} 条，详见原文）' if len(rows)>limit else ''))
    if section=='all' and not since and code=='SUCCESS' and not any(entries.values()):
        lines.append('缺少可提取的结构化记录，详见交付原文。')
    links=[]
    for f,label in [('events.jsonl','事件 E'),('final.txt','交付 F'),('stderr.log','错误')]:
        if f not in files:continue
        if f=='final.txt' and (since or not report or code not in ('SUCCESS','PARTIAL')):continue
        if f=='events.jsonl' and not since and report and code in ('SUCCESS','PARTIAL') and section in ('findings','pending','report'):continue
        if f=='stderr.log' and (since or (not patch_failures and code in ('SUCCESS','WAITING','RUNNING'))):continue
        prefix='E' if f=='events.jsonl' else 'F'
        first=re.search(r'\b'+prefix+r'(\d+)\b',' '.join(lines[first_detail:]))
        line=(patch_failures or [None])[0] if f=='stderr.log' else (first[1] if first else None)
        links.append(link(f,label,line))
    if not links and 'task.jsonl' in files:links.append(link('task.jsonl','状态'))
    if links:lines.append('L3 '+' · '.join(links))
    return '\n'.join(lines)


class Jobs:
    def __init__(self, root, client, worker, instance):
        self.root, self.client, self.worker, self.instance = root, client, worker, instance
        self.instances={instance}
        self.session_only = client=='astra'
        self.directory = root/client
        self.directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.path = self.directory/'jobs.json'
        self.lock = self.directory/'jobs.lock'

    def read(self):
        # Only the allocator sees every session in the audit pool.
        rows=self.index()
        if self.session_only:
            return {n:r for n,r in rows.items() if r['instance']==self.instance}
        return rows

    def index(self):
        return json.loads(self.path.read_text()) if self.path.exists() else {}

    def write(self, rows):
        tmp = self.path.with_suffix('.tmp')
        tmp.write_text(json.dumps(rows))
        os.replace(tmp, self.path)

    def record(self, row):
        from tasks import record
        path = self.root/row['instance']/'jobs'/row['job']/'task.jsonl'
        try:return record(path)
        except FileNotFoundError:return {}

    def reserve(self):
        from retention import reusable
        # Hold only this number until codex_run responds. A crashed relay releases it.
        with self.lock.open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            rows = self.index()
            choices = sorted((f'{self.worker}-{i}' for i in range(1,101)),
                             key=lambda k: rows.get(k,{}).get('created',0))
            for name in choices:
                lease = (self.directory/name).open('a')
                try:
                    fcntl.flock(lease, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    lease.close()
                    continue
                if name in rows:
                    old = rows[name]
                    rec = self.record(old)
                    if not (not rec and old.get('ended')) and not reusable(rec,self.client,self.worker):
                        lease.close()
                        continue
                return name,lease
        raise ValueError('all 100 job numbers are active or protected')

    def bind(self, name, job, replaces=None, options=None):
        with self.lock.open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            rows = self.index()
            previous = rows.get(name)
            rows[name] = dict(instance=self.instance, job=job, created=time.time_ns())
            opts=options or {}
            rows[name]['timeout_sec']=opts.get('timeout_sec',DEFAULT_BUDGET)
            rows[name]['soft_budget']=True
            if not self.session_only:rows[name]['time_managed']=True
            if opts.get('gpu_ids'):rows[name]['gpu_ids']=opts['gpu_ids']
            if opts.get('thread_id'):rows[name]['resume_thread']=opts['thread_id']
            if not self.session_only:rows[name]['effort']=opts.get('reasoning_effort','high')
            if replaces:rows[name]['replaces']=replaces
            self.write(rows)
            # Audit logs use retention.audit_jobs after exit, independently of ID reuse.
            if previous and not self.session_only:
                try:self.recycle(previous)
                except (ValueError,OSError) as exc:print('job cleanup deferred:',exc,file=sys.stderr)
            return rows[name]['created']

    def recycle(self, row):
        rec = self.record(row)
        from retention import reusable,job_files
        if not reusable(rec,self.client,self.worker):return
        if not re.fullmatch('[0-9a-f]{32}',row['instance']) or not re.fullmatch('cx-[0-9]+',row['job']):return
        directory = Path(rec['dir'])
        if directory.resolve()!=directory or rec['instance']!=row['instance'] or rec['job']!=row['job']:return
        files=job_files(directory)
        if not files:return
        for path in files:path.unlink()
        directory.rmdir()

    def predecessor(self, args):
        from tasks import active
        if self.session_only and any(k in args for k in ('thread_id','replaces','reasoning_effort')):
            raise ValueError('audit jobs are isolated and use a fixed effort')
        target=args.pop('replaces',None)
        thread=args.get('thread_id')
        if not target and not thread:return None
        matches=[]
        for name,row in self.read().items():
            if target and target!=name:continue
            rec=self.record(row)
            if not rec or rec.get('client')!=self.client:continue
            if not target and rec.get('thread')!=thread:continue
            if rec.get('status') not in ('waiting','running','recover'):continue
            if active(Path(rec['dir'])/'task.jsonl',rec):
                raise ValueError('original worker still running')
            matches.append(rec)
        if target and not matches:raise ValueError('replaces must identify a stopped failure on this client')
        return max(matches,key=lambda r:r['at'])['uid'] if matches else None

    def resume(self,thread,args):
        from tasks import active,record
        # Serialize the short interval between admission and the queued job's index entry.
        with contextlib.ExitStack() as leases:
            gate=leases.enter_context((self.directory/'resume.lock').open('a'))
            try:fcntl.flock(gate,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError:raise ValueError('resume dispatch pending; retry after acknowledgement')
            for row in self.read().values():
                if row.get('resume_thread')==thread and not row.get('ended'):
                    rec=self.record(row)
                    if not rec or (not rec.get('thread') and active(Path(rec['dir'])/'task.jsonl',rec)):
                        raise ValueError('original thread already queued')
            owners=set()
            latest=None
            for path in self.root.glob('*/jobs/cx-*/task.jsonl'):
                try:rec=record(path)
                except FileNotFoundError:continue
                if rec.get('thread')!=thread:continue
                owners.add(rec.get('client'))
                if active(path,rec):raise ValueError('original worker still running')
                if latest is None or rec['at']>latest['at']:latest=rec
            for client in ('codex','antigravity'):
                path=self.root/client/'threads.jsonl'
                if path.exists() and json.dumps(thread) in path.read_text().splitlines():owners.add(client)
            if owners!={self.client}:raise ValueError('thread not owned by this client and worker')
            if latest is None:raise ValueError('thread has no retained job')
            if not latest.get('persistent') or Path(args.get('cwd','')).resolve()!=Path(latest['cwd']):
                raise ValueError('resume requires a persistent thread and its original cwd')
            name,lease=self.reserve()
            leases.enter_context(lease)
            return name,leases.pop_all()

    def translate(self, params):
        tool = params.get('name')
        args = params.get('arguments',{})
        if tool == 'codex_run':
            thread = args.get('thread_id')
            if thread:return self.resume(thread,args)
            return self.reserve()
        if tool not in ('codex_cancel','codex_status','codex_output','codex_result'):return None,None
        key = 'id' if tool == 'codex_output' else 'job'
        name,sep,tail = str(args.get(key,'')).partition(':')
        row = self.read().get(name)
        if not row or row['instance'] != self.instance:
            if self.session_only:raise ValueError('expected a sol-1…100 job from this connection')
            raise ValueError('unknown or previous instance job; check codex_list before resuming')
        args[key] = row['job']+sep+tail
        return name,None

    def remember(self, name, state):
        # SIGTERM alone cannot distinguish cancellation from timeout. Only
        # the MCP owner can give us this information. Never overwrite a reuse.
        from tasks import active,append
        with self.lock.open('a') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            rows=self.index()
            row=rows.get(name)
            if not row or row['instance']!=self.instance:return
            if row.get('outcome')==state and row.get('ended'):return
            row.update(ended=True, outcome=state)
            self.write(rows)
            rec=self.record(row)
            if not rec:return
            path=Path(rec['dir'])/'task.jsonl'
            if active(path,rec):return
            if (rec.get('outcome') is None or
                (state in ('TIMEOUT','CANCELLED') and rec.get('outcome') in ('INTERRUPTED','FAILED'))) and rec.get('status') not in ('accepted','retired'):
                append(path,status='recover',outcome=state,reason='MCP '+state)

    def local(self,name,row):
        from tasks import active
        rec=self.record(row)
        if not rec:
            return None
        if rec.get('client')!=self.client:return None
        rec['short_id']=name
        if rec.get('status') in ('running','waiting') and not active(Path(rec['dir'])/'task.jsonl',rec):
            rec.update(status='inspect',outcome='INTERRUPTED')
        if rec.get('outcome') in (None,'INTERRUPTED','FAILED') and row.get('outcome') in ('TIMEOUT','CANCELLED') and rec['status'] in ('recover','inspect'):
            rec.update(outcome=row['outcome'],reason='MCP '+row['outcome'])
        return rec

    def snapshot(self, name, row):
        from tasks import outcome
        rec=self.local(name,row)
        if not rec:
            current=row['instance']==self.instance or row['instance'] in self.instances
            code=row.get('outcome') or ('QUEUED' if current else 'UNCONFIRMED')
            return code, f"{name} {code}"
        code=outcome(rec)
        parts=[name,code,"uid="+rec["uid"]]
        if rec.get("verdict"):parts.append('audit_verdict='+rec["verdict"])
        if code not in ('RUNNING','WAITING') and rec.get('duration_sec') is not None:
            parts.append(f"elapsed={int(rec['duration_sec'])}s")
        remaining=clock_text(rec,code)
        if remaining:parts.append(remaining)
        if rec.get('clock_warning'):parts.append(rec['clock_warning'])
        if rec.get('soft_stop') and not remaining:parts.append('budget_reached')
        if code=='TIMEOUT':parts.append('phase~'+timeout_phase(rec))
        if rec.get('steer_sent'):parts.append(steering.status(rec))
        if rec.get('network_pending'):parts.append('network_pending')
        if rec.get("activity"):
            parts.append("last_action="+rec["activity"])
        if rec.get('reason'):parts.append('reason='+rec['reason'][:160])
        if rec.get('persistent') and rec.get('thread') and code not in ('RUNNING','WAITING'):
            parts.append('thread_id='+rec['thread'])
        return code,' '.join(parts)

    def summary(self,args):
        name=args.get('job')
        row=self.read().get(name)
        if not row:raise ValueError('unknown job on this service')
        rec=self.local(name,row)
        if not rec:return self.snapshot(name,row)[1]+' (no execution record)'
        if args.get('uid') is not None and args['uid']!=rec['uid']:
            raise ValueError('UID mismatch; check the job number')
        result=summarize(rec,args.get('section','all'),args.get('since',0),args.get('evidence'))
        if self.read().get(name,{}).get('created')!=row.get('created'):
            raise ValueError('job number reused; verify UID')
        return result

    def recovered(self,params):
        # Read-only after reconnect. No stale cancel, output or resume by short id.
        from tasks import report
        tool=params.get('name')
        if tool not in ('codex_result','codex_status'):return
        args=params.get('arguments',{})
        name=args.get('job')
        row=self.read().get(name)
        if not row or row['instance']==self.instance:return
        rec=self.local(name,row)
        if not rec:
            return f"job={name} outcome={row.get('outcome','UNCONFIRMED')} instance={row['instance']} no execution record"
        if rec['status'] in ('running','waiting'):return self.snapshot(name,row)[1]
        body=report(rec)
        if tool=='codex_result' and rec['status'] not in ('running','waiting'):
            final=Path(rec['dir'])/'final.txt'
            if final.is_file() and not final.is_symlink():
                offset=max(0,int(args.get('offset') or 0))
                size=min(262144,max(1,int(args.get('max_bytes') or 32768)))
                with final.open('rb') as handle:
                    handle.seek(offset)
                    chunk=handle.read(size+1)
                if len(chunk)>size:body+=f" next_offset={offset+size}"
                body+='\n---\n'+chunk[:size].decode(errors='replace')
        return body

    def disconnected(self):
        # A Job may have been acknowledged but never acquired a slot.
        with self.lock.open('a') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            rows=self.index()
            changed=False
            for row in rows.values():
                if row['instance']!=self.instance or row.get('ended'):continue
                rec=self.record(row)
                if not rec:
                    row.update(ended=True,outcome='INTERRUPTED')
                elif self.session_only:
                    # The audit log may expire before this ID is needed again.
                    # A remaining record still requires a live-lock check in reserve().
                    row.update(ended=True,outcome=rec.get('outcome') or 'INTERRUPTED')
                else:continue
                changed=True
            if changed:self.write(rows)

    def answer(self, tool, name, response, replaces=None, options=None):
        result = response.get('result',{})
        if result.get('isError') or not result.get('content'):return
        item = result['content'][0]
        body = item.get('text','')
        from tasks import outcome,report
        if tool == 'codex_list':
            rows=self.read()
            names={r['job']:k for k,r in rows.items() if r['instance']==self.instance}
            lines=[]
            for line in body.splitlines():
                job,_,rest=line.partition(' ')
                if job not in names:continue
                key=names[job]
                state=rest.split(' ',1)[0]
                if state in ('running','queued') and not (options or {}).get('_monitor_only'):
                    saved=self.local(key,rows[key])
                    clock=clock_text(saved,outcome(saved)) if saved else ''
                    rest=' '.join(x for x in (state,clock,rest.split(' ',2)[-1]) if x)
                if state in ('canceled','timed_out'):
                    self.remember(key,'TIMEOUT' if state=='timed_out' else 'CANCELLED')
                elif state in ('failed','succeeded'):
                    self.remember(key,'FAILED' if state=='failed' else 'SUCCESS')
                if not (options or {}).get('_monitor_only') and state in ('succeeded','failed','canceled','timed_out'):
                    saved=self.local(key,rows[key])
                    if saved:
                        code=outcome(saved)
                        # Keep the local outcome whenever it adds information to the MCP state.
                        if (state,code) not in (('succeeded','SUCCESS'),('failed','FAILED'),
                                                ('timed_out','TIMEOUT'),('canceled','CANCELLED')):
                            rest+=' outcome='+code
                        if saved.get('verdict'):rest+=' audit_verdict='+saved['verdict']
                lines.append(key+' '+rest)
            if options and options.get('_monitor_only'):return
            try:limit=min(100,max(1,int((options or {}).get('limit') or 20)))
            except (TypeError,ValueError):limit=20
            query=(options or {}).get('state')
            mapping={'SUCCESS':'succeeded','WAITING':'queued','RUNNING':'running',
                     'TIMEOUT':'timed_out','CANCELLED':'canceled'}
            for key,row in sorted(rows.items(),key=lambda pair:pair[1]['created'],reverse=True):
                if len(lines)>=limit:break
                if row['instance'] in self.instances:continue
                saved=self.local(key,row)
                code=outcome(saved) if saved else row.get('outcome')
                if query and query!=mapping.get(code,'failed'):continue
                if saved and saved['status'] not in ('accepted','retired'):
                    lines.append(f"{key} previous {outcome(saved)} {clock_text(saved,outcome(saved))} uid={saved['uid']} cwd={saved['cwd']}")
                elif not saved and row.get('outcome'):
                    lines.append(f"{key} previous {row['outcome']} no execution record")
            item['text']='\n'.join(lines) or 'no current jobs'
            return
        if tool=='codex_output':
            if self.session_only and name:
                item['text']=re.sub(r'(continue with codex_output id=)cx-\d+(?=:)',r'\g<1>'+name,body)
            return
        match=re.match(r'job=(cx-\d+)\b',body)
        if not match:return
        if not name:return
        if tool=='codex_run':created=self.bind(name,match[1],replaces,options)
        item['text']='job='+name+body[match.end():]
        if tool=='codex_run':
            item['text']=re.sub(r' timeout=\S+(?= |$)','',item['text'],count=1)
            if self.client in ('codex','antigravity'):
                prefix='codex:' if self.client=='codex' else ''
                if self.client=='antigravity' and Path(__file__).with_name('duet_handoff.py').is_file():item['text']+=' handoff_v1'
                item['text']+=f' listen={prefix}{name}@{created}'
                if self.client=='antigravity' and (options or {}).get('_handoff_ticket'):
                    try:
                        import duet_handoff
                        duet_handoff.acknowledge(options['_handoff_ticket'],f'{name}@{created}')
                        item['text']+=' handoff=submitted_verify_running'
                    except Exception:
                        item['text']+=' handoff=check_registry_do_not_resend'
            return name
        state=body[match.end():].strip().partition(' ')[0]
        if state in ('running','queued'):
            item['text']=re.sub(r'^(job=\S+ (?:running|queued)) \S+',r'\1',item['text'])
        if state=='timed_out':
            item['text']=re.sub(r' timeout=\S+','',item['text'],count=1)
        if state in ('failed','timed_out','canceled'):
            self.remember(name,{'failed':'FAILED','timed_out':'TIMEOUT','canceled':'CANCELLED'}[state])
        if tool in ('codex_result','codex_status','codex_cancel'):
            row=self.read().get(name)
            if row and row['instance']==self.instance:
                saved=self.local(name,row)
                if saved and outcome(saved) not in ('SUCCESS','WAITING','RUNNING'):
                    item['text']+='\n'+report(saved)
                elif saved:
                    # The native header already identifies the job.
                    details=self.snapshot(name,row)[1].partition(' ')[2]
                    item['text']+='\n'+details
                elif row.get('outcome'):
                    item['text']+='\noutcome='+row['outcome']


def listen(state, ticket, *, interval=300, poll=2, shared=True):
    """Read a client-scoped task ticket locally. No model or MCP calls."""
    from tasks import active,outcome
    client='codex' if ticket.startswith('codex:') else 'antigravity'
    ticket=ticket.removeprefix('codex:')
    match=re.fullmatch(r'((sol|astra)-(?:[1-9][0-9]?|100))@([0-9]{1,20})',ticket)
    if not match:raise ValueError('use the listen ticket from codex_run')
    name,worker,created=match.groups()
    root=state/('direct' if worker=='sol' else 'review')
    if not (root/client/'jobs.json').is_file():raise ValueError(f'no {client} job index')
    jobs=Jobs(root,client,worker,None)

    def lookup():
        row=jobs.read().get(name)
        if not row or str(row['created'])!=created:
            raise ValueError(f'{name} missing or reused; verify original UID')
        return row

    initial=lookup()
    jobs.instance=initial['instance']
    if shared and client=='antigravity':
        directory=root/client/'listeners'
        directory.mkdir(mode=0o700,exist_ok=True)
        with (directory/name).open('a') as gate:
            return _shared(state,ticket,gate)
    last=uid=interrupted=None
    next_update=time.monotonic()+interval
    while True:
        row=lookup()
        rec=jobs.local(name,row)
        now=time.monotonic()
        if rec:
            if uid and uid!=rec['uid']:raise ValueError('job UID changed')
            uid=rec['uid']
            code=outcome(rec)
            if code not in ('WAITING','RUNNING') and active(Path(rec['dir'])/'task.jsonl',rec):
                time.sleep(poll)
                continue
            if code=='INTERRUPTED' and not row.get('ended'):
                # The relay needs one monitor tick to distinguish cancel/timeout.
                if interrupted is None:interrupted=now
                if now-interrupted<6:
                    time.sleep(poll)
                    continue
            if code not in ('WAITING','RUNNING'):
                result=summarize(rec)
                lookup()
                if client=='antigravity' and row.get('replaces'):
                    try:
                        import duet_handoff
                        receipt=duet_handoff.result(ticket)
                        if receipt:result='DUET_HANDOFF '+json.dumps(receipt)+'\n'+result
                    except Exception:print('Check handoff registry before retry',flush=True)
                print(result,flush=True)
                return result
        else:
            if uid:raise ValueError('lost job record; verify original UID')
            if row.get('ended'):
                result=name+' '+row.get('outcome','UNCONFIRMED')+' no execution record'
                print(result,flush=True)
                return result
            # A dead connection must not leave the listener waiting on a phantom queue.
            fd=os.open(root/jobs.instance,os.O_RDONLY|os.O_DIRECTORY)
            try:
                try:fcntl.flock(fd,fcntl.LOCK_EX|fcntl.LOCK_NB)
                except BlockingIOError:pass
                else:
                    if lookup().get('ended'):continue
                    raise ValueError('relay disconnected before execution; check original job')
            finally:os.close(fd)
            code='QUEUED'
        state_key=(code,(rec or {}).get('activity'),(rec or {}).get('soft_stop'),(rec or {}).get('network_pending'))
        if now>=next_update:
            if state_key!=last:
                _,line=jobs.snapshot(name,row)
                lookup()
                print(line,flush=True)
                last=state_key
            next_update=now+interval
        time.sleep(poll)


class NativePool:
    """Route one MCP connection across native processes (16 slots each)."""
    def __init__(self,client,worker,instance,env):
        import queue,uuid
        from tasks import RULES
        count=1
        if env.get('WORKER_ROUTE')=='direct':
            width=int(env['CODEX_MCP_MAX_CONCURRENCY'])
            count=(RULES['direct']['limit']+width-1)//width
        self.root=Path(env['CODEX_MCP_JOBS_DIR']).parents[1]
        self.jobs={}
        self.procs={}
        self.owners=[]
        self.inbox=queue.Queue()
        self.groups={}
        self.assigned={}
        for i in range(count):
            key=uuid.uuid4().hex if i else instance
            folder=self.root/key
            jobs=Jobs(self.root,client,worker,key)
            self.jobs[key]=jobs
            jobs.instances=self.jobs.keys()
            if client in ('codex','antigravity'):
                folder.mkdir(mode=0o700,exist_ok=True)
                owner=os.open(folder,os.O_RDONLY|os.O_DIRECTORY)
                fcntl.flock(owner,fcntl.LOCK_SH)
                self.owners.append(owner)
            child=dict(env,WORKER_INSTANCE=key,CODEX_MCP_JOBS_DIR=str(folder/'jobs'))
            binary=Path(__file__).resolve().with_name('codex-mcp-time')
            if not jobs.session_only:
                child['DUET_MANAGED_CLOCK']='1'
            proc=subprocess.Popen([binary],env=child,
                                  stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True)
            self.procs[key]=proc
            threading.Thread(target=self.read,args=(key,proc),daemon=True).start()
        self.primary=self.jobs[instance]

    def read(self,key,proc):
        try:
            for line in proc.stdout:self.inbox.put((key,line))
        finally:self.inbox.put((key,None))

    def target(self,tool,options):
        if len(self.jobs)>1 and tool in ('codex_status','codex_output','codex_cancel','codex_result'):
            name=str(options.get('id' if tool=='codex_output' else 'job','')).partition(':')[0]
            key=self.primary.read().get(name,{}).get('instance')
            return self.jobs.get(key,self.primary)
        return self.primary

    def assign(self,name,options):
        # Pin concurrent submissions for one cwd to the same native queue.
        cwd=os.path.realpath(options.get('cwd') or os.getcwd())
        load=dict.fromkeys(self.jobs,0)
        for key,path in self.assigned.values():
            if path==cwd:break
            load[key]+=1
        else:key=min(load,key=load.get)
        self.assigned[name]=(key,cwd)
        return self.jobs[key]

    def send(self,msg,target):
        broadcast=(msg.get('method') in ('initialize','notifications/initialized','notifications/cancelled')
                   or (msg.get('params') or {}).get('name')=='codex_list')
        if broadcast and 'id' in msg and len(self.jobs)>1:
            self.groups[msg['id']]=[]
        data=json.dumps(msg,ensure_ascii=False)+'\n'
        for p in self.procs.values() if broadcast else [self.procs[target.instance]]:
            p.stdin.write(data)
            p.stdin.flush()

    def collect(self,msg,info):
        # Each backend has already translated its own native IDs to client short IDs.
        group=self.groups.get(msg.get('id'))
        if group is None:return msg
        group.append(msg)
        if len(group)<len(self.procs):return None
        del self.groups[msg['id']]
        for reply in group:
            if 'error' in reply or reply.get('result',{}).get('isError'):return reply
        if not info or info[-1]:return msg
        rows=self.primary.read()
        lines={}
        for reply in group:
            for line in reply['result']['content'][0]['text'].splitlines():
                name=line.partition(' ')[0]
                if name in rows:lines[name]=line
        try:limit=max(1,min(100,int(info[4].get('limit') or 20)))
        except (TypeError,ValueError):limit=20
        order=sorted(lines,key=lambda n:rows[n]['created'],reverse=True)
        msg['result']['content'][0]['text']='\n'.join(lines[n] for n in order[:limit]) or 'no current jobs'
        return msg

    def close(self):
        for p in self.procs.values():
            if not p.stdin.closed:
                try:p.stdin.close()
                except BrokenPipeError:pass


def serve(client,worker,instance,env):
    import gpu
    pool=NativePool(client,worker,instance,env)
    jobs=pool.primary
    parent=json.loads(env.get('DUET_GPU_CONTEXT','{}')) if jobs.session_only else None
    pending = {}
    out = threading.Lock()
    def emit(msg):
        try:
            with out:print(json.dumps(msg,ensure_ascii=False),flush=True)
        except BrokenPipeError:
            # Preserve job bookkeeping even when the caller disappears.
            pass

    # Only the relay talks to the MCP subprocess. Local sampling never calls a model.
    writer=threading.Lock()
    closing=threading.Event()
    changed=threading.Condition()
    active_jobs=set()
    checking=threading.Event()

    def forward(msg,target=jobs):
        with writer:
            if not closing.is_set():pool.send(msg,target)

    def monitor():
        while not closing.wait(5):
            with changed:
                if not active_jobs or checking.is_set():continue
                checking.set()
                check_id=f'duet-{instance}-{time.monotonic_ns()}'
                pending[check_id]=('codex_list',None,None,None,{'limit':100},True)
            forward(dict(jsonrpc='2.0',id=check_id,method='tools/call',
                         params=dict(name='codex_list',arguments=dict(limit=100))))

    def summary(msg):
        try:
            text=jobs.summary(msg['params'].get('arguments',{}))
            result=dict(content=[dict(type='text',text=text)])
        except (ValueError,TypeError,OSError,KeyError) as exc:
            result=dict(isError=True,content=[dict(type='text',text=str(exc))])
        emit(dict(jsonrpc='2.0',id=msg['id'],result=result))

    def watch(msg):
        args=msg['params'].get('arguments',{})
        try:
            names=args.get('jobs')
            if not isinstance(names,list) or not 1<=len(names)<=100 or not all(isinstance(n,str) for n in names):
                raise ValueError('jobs must contain 1 to 100 short job IDs')
            duration=min(120,max(0,int(args.get('wait_sec',0))))
            until=time.monotonic()+duration
            rows=jobs.read()
            if any(n not in rows for n in names):raise ValueError('unknown job on this service')
            token=(msg['params'].get('_meta') or {}).get('progressToken')
            next_update=time.monotonic()+15
            with changed:
                while True:
                    fresh=jobs.read()
                    summaries=[]
                    done=False
                    for n in names:
                        row=fresh.get(n)
                        if not row or row['created']!=rows[n]['created']:
                            raise ValueError('job number reused; verify UID')
                        code,line=jobs.snapshot(n,row)
                        summaries.append(line)
                        if code not in ('RUNNING','WAITING','QUEUED'):
                            # Allow MCP to disambiguate SIGTERM (cancel vs. deadline).
                            if code!='INTERRUPTED' or n not in active_jobs:done=True
                    left=until-time.monotonic()
                    if closing.is_set() or done or left<=0:break
                    if token is not None and time.monotonic()>=next_update:
                        next_update=time.monotonic()+15
                        emit(dict(jsonrpc='2.0',method='notifications/progress',
                                  params=dict(progressToken=token,progress=duration-int(left),
                                              message='\n'.join(summaries))))
                    changed.wait(min(left,2))
            result=dict(content=[dict(type='text',text='\n'.join(summaries))])
        except (ValueError,TypeError,OSError) as exc:
            result=dict(isError=True,content=[dict(type='text',text=str(exc))])
        emit(dict(jsonrpc='2.0',id=msg['id'],result=result))

    def responses():
        try:
            live=set(pool.procs)
            while live:
                key,line=pool.inbox.get()
                if line is None:
                    live.remove(key)
                    if not closing.is_set():
                        closing.set()
                        with writer:pool.close()
                    continue
                source=pool.jobs[key]
                msg=json.loads(line)
                tools=msg.get('result',{}).get('tools',[])
                if tools:
                    tools.append(SUMMARY_TOOL)
                    if not jobs.session_only:tools.extend([steering.TOOL,clocks.TOOL])
                    tools.append(dict(name='codex_watch',
                        description='Local job status. Wait for any completion or interruption.',
                        inputSchema=dict(type='object',required=['jobs'],additionalProperties=False,properties={
                            'jobs':dict(type='array',items=dict(type='string'),minItems=1,maxItems=100),
                            'wait_sec':dict(type='integer',minimum=0,maximum=120,default=0)})))
                for schema in tools:
                    if schema['name']=='codex_run':
                        props=schema['inputSchema']['properties']
                        for key in ('profile','model'):props.pop(key,None)
                        props['sandbox']=dict(type='string',enum=['read-only'] if worker=='astra' else ['read-only','workspace-write'],default='read-only')
                        props['timeout_sec']=dict(type='integer',
                            minimum=1 if jobs.session_only else 0,
                            maximum=clocks.CHILD_MAX if jobs.session_only else clocks.MAX_SECONDS,
                            default=clocks.CHILD_DEFAULT if jobs.session_only else DEFAULT_BUDGET,
                            description=('Seconds within parent budget.' if jobs.session_only else
                            WORKER_TIME_HELP))
                        if gpu.IDS and (parent is None or parent.get('ids')):props['gpu_ids']=gpu.IDS
                        if jobs.session_only:continue
                        props['reasoning_effort']=dict(type='string',enum=['medium','high','xhigh'],
                            default='high',description='Checks/simple fixes, development, complex reasoning.')
                        props['replaces']=dict(type='string',
                            description='Stopped failure ID. Use thread_id to resume context. Retired on acceptance.')
                    if not jobs.session_only and schema['name']=='codex_list':
                        schema['description']+=' Includes prior jobs. Check UID and cwd before resume.'
                info = pending.get(msg.get('id'))
                if info:
                    tool,name,lease,replaces,options,internal = info
                    bound=None
                    try:bound=source.answer(tool,name,msg,replaces,{'_monitor_only':True} if internal else options)
                    except (OSError,ValueError) as exc:
                        print('local job record unavailable:',exc,file=sys.stderr)
                    finally:
                        if lease:lease.close()
                msg=pool.collect(msg,info)
                if msg is None:continue
                pending.pop(msg.get('id'),None)
                if info:
                    with changed:
                        if bound:active_jobs.add(bound)
                        elif tool=='codex_run':pool.assigned.pop(name,None)
                        if tool=='codex_list' and active_jobs:
                            rows=jobs.read()
                            for n in list(active_jobs):
                                if n not in rows or rows[n].get('ended'):
                                    active_jobs.discard(n)
                                    pool.assigned.pop(n,None)
                        changed.notify_all()
                if info and internal:
                    checking.clear()
                else:emit(msg)
        finally:
            with writer:pool.close()
            codes=[p.wait() for p in pool.procs.values()]
            try:
                for source in pool.jobs.values():source.disconnected()
            finally:os._exit(next((rc for rc in codes if rc),0))

    reader = threading.Thread(target=responses,daemon=True)
    reader.start()
    threading.Thread(target=monitor,daemon=True).start()
    try:
        for line in sys.stdin:
            msg = json.loads(line)
            target=jobs
            if msg.get('method')=='tools/call' and 'id' in msg:
                params = msg.get('params',{})
                try:
                    if params.get('name') in ('codex_steer','codex_time'):
                        if jobs.session_only:raise ValueError('steering unavailable on nested jobs')
                        action=clocks.extend if params['name']=='codex_time' else steering.submit
                        text=action(jobs,params.get('arguments') or {})
                        emit(dict(jsonrpc='2.0',id=msg['id'],result=dict(content=[dict(type='text',text=text)])))
                        continue
                    if params.get('name') in ('codex_watch','codex_summary'):
                        handler=watch if params['name']=='codex_watch' else summary
                        threading.Thread(target=handler,args=(msg,),daemon=True).start()
                        continue
                    options=params.get('arguments',{})
                    handoff_claim=None
                    if params.get('name')=='codex_run':
                        args=params.setdefault('arguments',{})
                        if client=='antigravity' and str(args.get('prompt','')).startswith('DUET_HANDOFF '):
                            if not Path(__file__).with_name('duet_handoff.py').is_file():raise ValueError('handoff not installed')
                            import duet_handoff
                            try:handoff_claim=duet_handoff.claim(jobs.root,worker,args)
                            except Exception as exc:raise ValueError('Handoff blocked; verify status before retry: '+type(exc).__name__) from exc
                        if not jobs.session_only:
                            args.setdefault('sandbox','read-only')
                            if args['sandbox'] not in ('read-only','workspace-write') or (worker=='astra' and args['sandbox']!='read-only'):
                                raise ValueError('Astra is read-only. Sol accepts read-only or workspace-write.')
                            if args.get('profile') or args.get('model'):
                                raise ValueError('Use the configured Worker account and model.')
                        args.setdefault('timeout_sec',clocks.CHILD_DEFAULT if jobs.session_only else DEFAULT_BUDGET)
                        work_budget(args['timeout_sec'],jobs.session_only)
                        options=args.copy()
                        gpu.grant(args.pop('gpu_ids',[]),args.get('cwd',''),parent)
                        if not jobs.session_only:
                            effort=args.pop('reasoning_effort','high')
                            if effort not in ('medium','high','xhigh'):raise ValueError('invalid reasoning_effort')
                        # Keep the requested budget for the worker, not the native kill switch.
                        args['timeout_sec']=HARD_LIMIT
                        if handoff_claim:options['_handoff_ticket']=handoff_claim[0]
                    target=pool.target(params.get('name'),options)
                    saved=target.recovered(params)
                    if saved is not None:
                        emit(dict(jsonrpc='2.0',id=msg['id'],result=dict(content=[dict(type='text',text=saved)])))
                        continue
                    replaces=jobs.predecessor(params.get('arguments',{})) if params.get('name')=='codex_run' else None
                    if params.get('name')=='codex_run' and 'cwd' in options and not isinstance(options['cwd'],str):
                        raise ValueError('cwd must be a path')
                    if handoff_claim and replaces!=handoff_claim[1]:raise ValueError('Handoff predecessor changed')
                    name,lease=target.translate(params)
                    if params.get('name')=='codex_run' and len(pool.jobs)>1:
                        with changed:target=pool.assign(name,options)
                except (TypeError,ValueError,OSError) as e:
                    emit(dict(jsonrpc='2.0',id=msg['id'],result=dict(isError=True,content=[dict(type='text',text=str(e))])))
                    continue
                pending[msg['id']] = params.get('name'),name,lease,replaces,options,False
            forward(msg,target)
    finally:
        closing.set()
        with changed:changed.notify_all()
        with writer:pool.close()
        reader.join()


def restore_listener(state,ticket):
    """Start at most one local reader per ticket, independent of the UI."""
    match=re.fullmatch(r'((sol|astra)-(?:[1-9][0-9]?|100))@([0-9]{1,20})',ticket)
    if not match:return
    name,worker,stamp=match.groups()
    route='direct' if worker=='sol' else 'review'
    folder=state/route/'antigravity'/'listeners'
    folder.mkdir(mode=0o700,parents=True,exist_ok=True)
    row=Jobs(state/route,'antigravity',worker,None).read().get(name)
    if not row or str(row['created'])!=stamp or row.get('ended'):return
    # A listener from before the upgrade does not participate in locking.
    for proc in Path('/proc').glob('[0-9]*'):
        try:
            if proc.stat().st_uid!=os.getuid():continue
            argv=(proc/'cmdline').read_bytes().rstrip(b'\0').split(b'\0')
            if argv[-3:]==[os.fsencode(state.parent/'tasks.py'),b'listen',ticket.encode()]:
                return
        except OSError:continue
    with (folder/name).open('a') as gate:
        try:fcntl.flock(gate,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError:return
        # Pass the held lock across exec. A subscriber takes over on failure.
        subprocess.Popen([sys.executable,'-B',str(Path(__file__).resolve()),ticket,str(gate.fileno())],
                         pass_fds=(gate.fileno(),),start_new_session=True,
                         stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)


def _shared(state,ticket,gate):
    import tempfile
    name=ticket.split('@')[0]
    root=state/('direct' if name.startswith('sol-') else 'review')
    folder=root/'antigravity'/'listeners'
    target=folder/(name+'.json')
    if not os.path.samestat(os.fstat(gate.fileno()),(folder/name).stat()):
        raise ValueError('wrong listener lock')
    fcntl.flock(gate,fcntl.LOCK_EX)
    def current():
        row=json.loads((folder.parent/'jobs.json').read_text()).get(name)
        if not row or ticket!=f"{name}@{row['created']}":raise ValueError('stale ticket')
        return row
    current()
    try:
        previous=json.loads(target.read_text())
        if previous['ticket']==ticket:
            print(previous['result'],flush=True)
            return
    except (OSError,KeyError,ValueError):pass
    result=listen(state,ticket,shared=False)
    current()
    with tempfile.NamedTemporaryFile(mode='w',dir=folder,delete=False) as f:
        json.dump(dict(ticket=ticket,result=result),f,ensure_ascii=False)
    os.replace(f.name,target)


if __name__=='__main__' and len(sys.argv)==3:
    with os.fdopen(int(sys.argv[2]),'a') as gate:
        _shared(Path(__file__).resolve().parent/'state',sys.argv[1],gate)
