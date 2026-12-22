"""Job-local steering. One journal for the task lifetime, including its receipts."""
from time_management import remaining
import contextlib
import fcntl
import json
import os
from pathlib import Path
import time

TOOL = dict(name='codex_steer',
    description='Queue a correction for a running job on this connection. Get full uid from codex_watch. Check steer_hook/steer_sent in watch or summary. Does not cancel active commands.',
    inputSchema=dict(type='object', required=['job','uid','message'], additionalProperties=False,
        properties=dict(job=dict(type='string'), uid=dict(type='string',pattern='^[a-f0-9]{32}$'),
                        message=dict(type='string',minLength=1,maxLength=2000))))


@contextlib.contextmanager
def journal(path):
    # Keep the lifetime flock on task.jsonl independent. Parallel hooks and
    # submitters serialize on the directory, without adding files to retention.
    fd=os.open(path.parent,os.O_DIRECTORY|os.O_RDONLY|os.O_NOFOLLOW)
    try:
        fcntl.flock(fd,fcntl.LOCK_EX)
        with path.open('rb') as src:
            state={}
            pending=[]
            for line in src:
                try:entry=json.loads(line)
                except ValueError:continue
                state.update(entry)
                if 'steer_message' in entry:pending.append(entry['steer_message'])
                if 'steer_hook' in entry:pending.clear()
        yield state,pending
    finally:
        os.close(fd)


def log(path,**fields):
    data=json.dumps(dict(fields,at=time.time()),ensure_ascii=False)+'\n'
    with path.open('ab',buffering=0) as stream:
        stream.write(data.encode())


def submit(jobs,args):
    from tasks import active
    name=args.get('job')
    text=args.get('message')
    if not isinstance(text,str) or not text.strip() or len(text)>2000:
        raise ValueError('message must contain 1..2000 characters')
    with jobs.lock.open('a') as gate:
        fcntl.flock(gate,fcntl.LOCK_SH)
        row=jobs.read().get(name)
        if not row or row['instance'] not in jobs.instances or row.get('ended'):
            raise ValueError('expected a live job on this connection')
        path=jobs.root/row['instance']/'jobs'/row['job']/'task.jsonl'
        if not path.is_file():raise ValueError('job has not started; check codex_watch')
        with journal(path) as (r,pending):
            uid=r.get('uid')
            if not uid or args.get('uid')!=uid or r.get('client')!=jobs.client or (
                r.get('job'),r.get('instance'))!=(row['job'],row['instance']):
                raise ValueError('job identity mismatch; verify UID with codex_watch')
            if not r.get('steer_enabled') or r.get('status')!='running' or r.get('steer_closed') or not active(path,r):
                raise ValueError('job is not accepting steering; check codex_summary')
            if remaining(r['deadline_mono'])<=0:
                raise ValueError('work budget expired; check final coverage')
            if sum(map(len,pending))+len(text)>2000 or len(pending)>=8:
                raise ValueError('pending messages full; wait for the next checkpoint')
            seq=r.get('steer_sent',0)+1
            log(path,steer_sent=seq,steer_message=text.strip())
    return f'{name} uid={uid} queued steer_sent={seq}; check steer_hook with codex_watch'


def status(r):
    sent=r.get('steer_sent',0)
    if not sent:return ''
    sent_to_hook=r.get('steer_hook',0)
    line=f'steer_hook={sent_to_hook} steer_sent={sent}'
    if sent_to_hook<sent:
        line+=' pending' if r.get('status')=='running' else ' undelivered'
    return line


def checkpoint(event):
    if event not in ('PreToolUse','PostToolUse','Stop'):return
    path=Path(os.environ['DUET_STEER_LOG'])
    with journal(path) as (r,pending):
        if not r.get('steer_enabled') or r.get('uid')!=os.environ.get('WORKER_PARENT') or r.get('status')!='running':return
        if not pending or remaining(r['deadline_mono'])<=0:
            if event=='Stop':log(path,steer_closed=True)
            return
        hint='主聊天补充指令（按顺序处理，保持原权限和预算，先核对已做工作，按最新要求继续并报告落实情况）\n'+'\n'.join(pending)
        if event=='Stop':
            reply=dict(decision='block',reason=hint)
        elif event=='PreToolUse':
            reply=dict(hookSpecificOutput=dict(hookEventName=event,permissionDecision='deny',
                      permissionDecisionReason='本次工具尚未执行。'+hint))
        else:
            reply=dict(hookSpecificOutput=dict(hookEventName=event,additionalContext=hint))
        print(json.dumps(reply,ensure_ascii=False),flush=True)
        log(path,steer_hook=r['steer_sent'],steer_event=event)
        return True
