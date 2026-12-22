"""Authoritative Worker time policy. Zero explicitly opts a host job out."""
import fcntl
import math
from pathlib import Path
import time

DEFAULT_BUDGET = 1800
HARD_LIMIT = 7200
CHILD_DEFAULT = 300
CHILD_MAX = 900
MAX_SECONDS = 2147483647

TOOL = dict(name='codex_time',
    description='Only when the user asks, add seconds to a running finite job on this connection. Use the full uid from codex_watch. Each call adds once. Check remaining before retrying.',
    inputSchema=dict(type='object', required=['job','uid','add_sec'], additionalProperties=False,
        properties=dict(job=dict(type='string'), uid=dict(type='string',pattern='^[a-f0-9]{32}$'),
                        add_sec=dict(type='integer',minimum=1,maximum=MAX_SECONDS))))


def work_budget(seconds, child=False):
    low,high=(1,CHILD_MAX) if child else (0,MAX_SECONDS)
    if type(seconds) is not int or not low<=seconds<=high:
        raise ValueError(f'timeout_sec must be an integer in {low}..{high}')
    return seconds


def remaining(deadline):
    deadline=float(deadline)
    return deadline-time.monotonic() if deadline else float('inf')


def clock_text(rec,code):
    if code not in ('RUNNING','WAITING') or 'deadline_mono' not in rec:return ''
    left=remaining(rec['deadline_mono'])
    if math.isinf(left):return 'remaining=不限时'
    if left<=0:return 'remaining=0s WRAP_UP'
    return f'remaining={math.ceil(left)}s'


def refresh(deadline,path,uid):
    """Only follow a matching job. On journal failure keep the last known limit."""
    deadline=float(deadline)
    if not path or not uid or not deadline:return deadline
    from steering import journal
    try:
        with journal(Path(path)) as (r,_):
            if r.get('uid')==uid and r.get('time_managed'):
                return max(deadline,float(r['deadline_mono']))
    except (OSError,KeyError,TypeError,ValueError):
        pass
    return deadline


def parent_deadline(env):
    return refresh(env['DUET_PARENT_DEADLINE'],env.get('DUET_PARENT_CLOCK'),env.get('WORKER_PARENT'))


def start_clock(env,route,options,started):
    seconds=work_budget(options.get('timeout_sec'),route=='audit')
    deadline=started+seconds if seconds else 0
    if route=='audit' and env.get('DUET_PARENT_DEADLINE'):
        parent=parent_deadline(env)
        if parent:deadline=min(deadline,parent)
    env.update(DUET_DEADLINE=str(deadline),
               DUET_EFFORT='medium' if route=='audit' else options.get('effort','high'))
    if route=='review':
        env['DUET_PARENT_DEADLINE']=str(deadline)
    return deadline


def clock_fields(options,deadline):
    seconds=options['timeout_sec']
    fields=dict(timeout_sec=seconds,deadline_mono=deadline)
    if options.get('time_managed'):
        fields.update(time_managed=True,initial_timeout_sec=seconds,
                      hard_budget_sec=max(HARD_LIMIT,seconds) if seconds else 0)
    return fields


def extend(jobs,args):
    from tasks import active
    from steering import journal,log
    name=args.get('job')
    add=args.get('add_sec')
    if set(args)!={'job','uid','add_sec'} or type(add) is not int or add<=0:
        raise ValueError('expected job, uid and positive integer add_sec')
    with jobs.lock.open('a') as gate:
        fcntl.flock(gate,fcntl.LOCK_SH)
        row=jobs.read().get(name)
        if not row or row['instance'] not in jobs.instances or row.get('ended'):
            raise ValueError('expected a live job on this connection')
        path=jobs.root/row['instance']/'jobs'/row['job']/'task.jsonl'
        with journal(path) as (r,_):
            if not args['uid'] or args['uid']!=r.get('uid') or r.get('client')!=jobs.client or (
                r.get('job'),r.get('instance'))!=(row['job'],row['instance']):
                raise ValueError('job identity mismatch; verify UID with codex_watch')
            if not r.get('time_managed') or r.get('status')!='running' or r.get('steer_closed') or not active(path,r):
                raise ValueError('expected a running time-managed job')
            if not r['deadline_mono']:raise ValueError('already unlimited')
            if r.get('soft_stop') or remaining(r['deadline_mono'])<=0:raise ValueError('work budget expired')
            total=work_budget(r['timeout_sec']+add)
            fields=dict(timeout_sec=total,deadline_mono=r['deadline_mono']+add,
                        hard_budget_sec=r['hard_budget_sec']+add,added_sec=add)
            log(path,**fields)
            return name+' '+clock_text(fields,'RUNNING')
