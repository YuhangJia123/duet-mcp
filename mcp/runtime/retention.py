"""Reclaim Worker threads after the last referencing job is recycled. Only Codex's thread/delete mutates history."""
from contextlib import ExitStack
import fcntl
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import sys

ROLES={'direct':'sol','review':'astra'}
KEEP=100

CLIENTS=('codex','antigravity')
STOPPED={'accepted','retired','review','recover','inspect'}


def reusable(rec,client,worker):
    # Check the live lock even after a crash or a recorded terminal status.
    from tasks import active
    if rec.get('client')!=client or not rec.get('uid'):return False
    if rec.get('status') not in STOPPED|{'waiting','running'}:return False
    if active(Path(rec['dir'])/'task.jsonl',rec):return False
    if not rec.get('persistent'):return True
    home=Path.home()/'.codex'
    db=home/'state_5.sqlite'
    if not db.is_file() or db.is_symlink():return False
    try:
        con=sqlite3.connect(db.as_uri()+'?mode=ro',uri=True,timeout=.2)
        try:
            row=con.execute("SELECT is_pinned,archived,source,originator,attached_thread_parent_id FROM threads WHERE id=?",(rec['thread'],)).fetchone()
            return row is None or row==(0,0,'exec','codex_exec',None)
        finally:con.close()
    except sqlite3.Error:return False


def job_files(directory):
    allowed={'events.jsonl','stderr.log','final.txt','outputs.jsonl','task.jsonl'}
    files=list(directory.iterdir())
    if any(p.name not in allowed or p.is_symlink() or not p.is_file() for p in files):return []
    return sorted(files,key=lambda p:p.name=='task.jsonl')


def audit_jobs(root,rows):
    # Ephemeral Astra -> Sol jobs have no persistent Codex thread.
    jobs=[]
    for r in rows:
        if r.get('route')!='audit' or r.get('persistent') is not False or r.get('status') not in STOPPED:continue
        if not re.fullmatch('[0-9a-f]{32}',r.get('instance','')) or not re.fullmatch('cx-[0-9]+',r.get('job','')):continue
        d=root/r['instance']/'jobs'/r['job']
        if d.resolve()!=d or d!=Path(r['dir']) or not job_files(d):continue
        jobs.append(d)
    return list(reversed(jobs[KEEP:]))


def prune(route,apply=False,client=None):
    import tasks
    root=tasks.STATE/route
    if route=='audit':
        def excess():
            return audit_jobs(root,tasks.all_records(route))
        if not apply:return [str(p) for p in excess()]
        if tasks.HERE!=Path.home()/'.local/share/duet' or root!=tasks.HERE/'state/audit':
            raise ValueError('only installed audit jobs may be pruned')
        with (root/'.sessions.lock').open('a') as lock:
            try:fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError:return []
            removed=[]
            for d in excess():
                r=tasks.record(d/'task.jsonl')
                if tasks.active(d/'task.jsonl',r):continue
                files=job_files(d)
                if not files:continue
                for f in files:f.unlink()
                d.rmdir()
                removed.append(r['uid'])
                tasks.append(root/'retention.jsonl',uid=r['uid'],action='expired audit log')
            return removed
    return []  # Never delete desktop Codex threads.
