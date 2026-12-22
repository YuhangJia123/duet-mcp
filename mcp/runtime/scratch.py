#!/usr/bin/env python3
"""Task-owned, single-purpose test outputs. Never walk the project or all of /tmp."""
import time, json, os, re, stat, sys, uuid
from pathlib import Path

ROOT=Path('/tmp').resolve()/f'duet-{os.getuid()}'
DATA={'.log','.tmp','.dat','.npy','.npz','.bin','.h5','.hdf5','.csv','.tsv','.out','.prof','.trace','.jsonl'}

def private(p):
    p.mkdir(mode=0o700,exist_ok=True)
    st=p.lstat()
    if not stat.S_ISDIR(st.st_mode) or st.st_uid!=os.getuid() or st.st_mode & 0o077 or p.resolve()!=p:
        raise ValueError('not a private directory: '+str(p))
    return p

def area(name):
    if name not in ('tests','batches'):raise ValueError(name)
    return private(private(ROOT)/name)

def batch_lock(batch,exclusive=False):
    import fcntl
    lock=(batch/'.lease').open('a')
    try: fcntl.flock(lock,(fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH)|fcntl.LOCK_NB)
    except OSError:
        lock.close()
        raise ValueError('batch in use')
    return lock

def project_dir(cwd):
    cwd=Path(cwd).resolve(strict=True)
    for parent in (cwd,*cwd.parents):
        if parent in (Path('/'),Path.home(),Path('/tmp').resolve()):break
        if parent.name=='benchmarks':return parent.parent
        if (parent/'benchmarks').is_dir():return parent
        if (parent/'.git').exists():break
    return cwd

def location(uid,cwd=None):
    if not re.fullmatch('[0-9a-f]{32}',uid):raise ValueError('expected full task UID')
    if cwd is None:return area('tests')/uid
    bench=project_dir(cwd)/'benchmarks'
    if bench.resolve()!=bench:raise ValueError('linked benchmark root')
    bench.mkdir(mode=0o700,exist_ok=True)
    return bench/uid

def create(uid,owner,cwd=None):
    d=location(uid,cwd)
    d.mkdir(mode=0o700)
    (d/'outputs').mkdir(mode=0o700)
    with (d/'label.json').open('x') as f:
        json.dump(dict(uid=uid,owner=owner,purpose='temporary-tests',inode=(d/'outputs').stat().st_ino),f)
    return d/'outputs'

def verify(uid,owner,outputs=None):
    d=location(uid)
    if outputs is not None:
        expected=Path(outputs)
        if expected!=d/'outputs':
            base=expected.parent.parent
            if (expected.name!='outputs' or expected.parent.name!=uid or
                    not (base.name=='benchmarks' or (base.name=='duet-tmp' and base.parent.name=='benchmarks'))):
                raise ValueError('unexpected output path')
            d=expected.parent
    p=d/'outputs'
    tag=d/'label.json'
    if any(x.is_symlink() for x in (d,p,tag)) or p.resolve()!=p or not p.is_dir():
        raise ValueError('moved scratch directory')
    if json.loads(tag.read_text())!=dict(uid=uid,owner=owner,purpose='temporary-tests',inode=p.stat().st_ino):
        raise ValueError('scratch owner mismatch')
    return p

def fingerprint(st):
    return [st.st_dev,st.st_ino,st.st_size,st.st_mtime_ns,st.st_ctime_ns]

def scan(p):
    # Require a data suffix, a non-executable regular file and a single link.
    found={}
    for base,dirs,files,fd in os.fwalk(p,follow_symlinks=False):
        if '.git' in dirs+files: raise ValueError('repository in scratch, retained')
        dirs[:]=[n for n in dirs if not n.startswith('.') and not os.path.ismount(Path(base)/n)]
        for n in files:
            if n.startswith('.') or Path(n).suffix.lower() not in DATA: continue
            s=os.stat(n,dir_fd=fd,follow_symlinks=False)
            if (not stat.S_ISREG(s.st_mode) or s.st_nlink!=1 or s.st_mode & 0o111
                or s.st_uid!=os.getuid() or s.st_dev!=p.stat().st_dev):continue
            with os.fdopen(os.open(n,os.O_RDONLY|os.O_NOFOLLOW,dir_fd=fd),'rb') as f:
                if f.read(4).startswith((b'#!',b'\x7fELF')):continue
                if fingerprint(os.fstat(f.fileno()))!=fingerprint(s):continue
            found[str((Path(base)/n).relative_to(p))]=fingerprint(s)
    return found

def seal(uid,owner,outputs=None):
    p=verify(uid,owner,outputs)
    data=scan(p)
    # Wait for a fresh filesystem tick before handing the outputs back for review.
    manifest=p.parent/'manifest.json'
    with manifest.open('x') as f:
        latest=max((v[-1] for v in data.values()),default=0)
        for _ in range(10):
            if os.fstat(f.fileno()).st_ctime_ns>latest:break
            time.sleep(.002)
            os.utime(f.fileno())
        boundary=os.fstat(f.fileno()).st_ctime_ns
        data={k:v for k,v in data.items() if v[-1]<boundary}
        json.dump(data,f)
    return len(data)

def clean(uid,owner,outputs=None):
    p=verify(uid,owner,outputs)
    manifest=p.parent/'manifest.json'
    if manifest.is_symlink():raise ValueError('invalid manifest')
    saved=json.loads(manifest.read_text())
    # Iterate only current eligible names, never treat manifest paths as arguments.
    current=scan(p)
    removed=[]
    for base,dirs,files,fd in os.fwalk(p,follow_symlinks=False):
        dirs[:]=[n for n in dirs if not n.startswith('.') and not os.path.ismount(Path(base)/n)]
        for n in files:
            rel=str((Path(base)/n).relative_to(p))
            if rel not in saved or current.get(rel)!=saved[rel]:continue
            if fingerprint(os.stat(n,dir_fd=fd,follow_symlinks=False))!=saved[rel]:continue
            os.unlink(n,dir_fd=fd)
            removed.append(rel)
    retained=[str(x.relative_to(p)) for x in p.rglob('*') if x.is_symlink() or not x.is_dir()]
    if not retained:
        for base,_,_ in os.walk(p,topdown=False):
            try:os.rmdir(base)
            except OSError:pass
        if not p.exists() and {f.name for f in p.parent.iterdir()}=={'label.json','manifest.json'}:
            manifest.unlink()
            (p.parent/'label.json').unlink()
            p.parent.rmdir()
    return dict(directory=str(p),removed=removed,retained=retained)

if __name__=='__main__':
    import argparse
    parser=argparse.ArgumentParser()
    parser.add_argument('action',choices=('new','seal','accept'))
    parser.add_argument('uid',nargs='?')
    args=parser.parse_args()
    if args.action=='new':print(create(uuid.uuid4().hex,'main',Path.cwd()))
    elif not args.uid:parser.error('task UID required')
    else:
        if not re.fullmatch('[0-9a-f]{32}',args.uid):parser.error('invalid task UID')
        bench=project_dir(Path.cwd())/'benchmarks'
        paths=[base/args.uid/'outputs' for base in (bench,bench/'duet-tmp',ROOT/'tests')]
        matches=[p for p in paths if p.exists()]
        if len(matches)!=1:parser.error('missing or ambiguous task directory')
        path=matches[0]
        if args.action=='seal':print(seal(args.uid,'main',path))
        else:print(json.dumps(clean(args.uid,'main',path),ensure_ascii=False))
