#!/usr/bin/env python3
"""A batch lives entirely in /tmp. No changes to the source repo's Git metadata."""
import scratch
import argparse, json, os, stat, subprocess, tempfile
from pathlib import Path

def run(root, *args, data=None, env=None):
    r=subprocess.run(['git','-c','core.hooksPath=/dev/null','-C',root,*args],
                     input=data, stdout=subprocess.PIPE, stderr=subprocess.PIPE,env=env)
    if r.returncode:
        raise ValueError(r.stderr.decode(errors='replace') or f'git {args[0]} failed')
    return r.stdout

def lines(blob):
    return [os.fsdecode(f) for f in blob.split(b'\0') if f]

def safe(root,name):
    p=root/name
    if not name or Path(name).is_absolute() or '..' in Path(name).parts or '.git' in Path(name).parts or p.resolve()!=p:
        raise ValueError(f'unsafe path or symlink: {name}')
    return p

def files(root,extra):
    names=set(lines(run(root,'ls-files','-z')))
    for name in extra:
        if not safe(root,name).is_file(): raise ValueError(name)
        names.add(name)
    result=[]
    total=0
    for name in sorted(names):
        p=safe(root,name)
        if not p.exists(): continue
        if not p.is_file(): raise ValueError(f'unsupported submodule or special file: {name}')
        total+=p.stat().st_size
        if total>128*1024*1024: raise ValueError('snapshot over 128 MiB, narrow input set')
        result.append(name)
    return result

def create(root,count,extra):
    limit=json.loads(Path(__file__).with_name('policies.json').read_text())['direct']['limit']
    if not 1<=count<=limit: raise ValueError(f'choose 1..{limit} workers')
    root=Path(os.fsdecode(run(root,'rev-parse','--show-toplevel').strip())).resolve()
    if run(root,'ls-files','-u'): raise ValueError('resolve existing conflicts before snapshot')
    names=files(root,extra)
    batch=Path(tempfile.mkdtemp(prefix='workers-',dir=scratch.area('batches')))
    repo=batch/'snapshot.git'
    run(batch,'init','--bare',repo)
    manifest=bytearray()
    for name in names:
        p=root/name
        mode='100755' if p.stat().st_mode & stat.S_IXUSR else '100644'
        oid=run(repo,'hash-object','-w','--stdin',data=p.read_bytes()).strip()
        manifest.extend(mode.encode()+b' '+oid+b'\t'+os.fsencode(name)+b'\0')
    run(repo,'update-index','-z','--index-info',data=manifest)
    tree=run(repo,'write-tree').strip()
    env=dict(os.environ,GIT_AUTHOR_NAME='Snapshot',GIT_AUTHOR_EMAIL='local@localhost',
             GIT_COMMITTER_NAME='Snapshot',GIT_COMMITTER_EMAIL='local@localhost')
    base=run(repo,'commit-tree',tree,'-m','batch baseline',env=env).strip().decode()
    meta=dict(batch=batch.name,repo_inode=repo.stat().st_ino,source=str(root),head=run(root,'rev-parse','HEAD').decode().strip(),base=base,count=count,extra=extra)
    (batch/'batch.json').write_text(json.dumps(meta))
    for i in range(1,count+1):
        run(repo,'worktree','add','--detach',batch/f'w{i}',base)
    return batch

def patch(root,base,extra):
    # Use a private index, preserving both the source and the worker's staged edits.
    idx=Path(tempfile.mkdtemp(dir=root.parent,prefix='index-'))/'index'
    env=dict(os.environ,GIT_INDEX_FILE=str(idx))
    run(root,'read-tree',base,env=env)
    paths=set(lines(run(root,'ls-files','-z','--cached',env=env)))
    paths.update(extra)
    total=0
    for name in paths:
        p=safe(root,name)
        if not p.is_file(): raise ValueError(f'missing file or deletion needs separate review: {name}')
        total+=p.stat().st_size
        if total>128*1024*1024: raise ValueError('code diff over 128 MiB')
    run(root,'update-index','--add','-z','--stdin',data=b''.join(os.fsencode(x)+b'\0' for x in paths),env=env)
    return run(root,'diff','--cached','--no-ext-diff','--no-textconv','--binary','--no-renames',base,env=env)

def integrate(batch,selected,extras):
    meta=json.loads((batch/'batch.json').read_text())
    base=meta['base']
    if not selected or len(set(selected))!=len(selected): raise ValueError('select distinct worktrees')
    out=Path(tempfile.mkdtemp(dir=batch,prefix='review-'))
    merged=out/'merged'
    run(batch/'snapshot.git','worktree','add','--detach',merged,base)
    print('review',out,flush=True)
    new=[]
    for w in selected:
        if w not in [f'w{i+1}' for i in range(meta['count'])]: raise ValueError(w)
        root=batch/w
        other=lines(run(root,'ls-files','--others','--exclude-standard','-z'))
        extra=[name for worker,name in extras if worker==w]
        excluded=set(other+lines(run(root,'diff','--name-only','--diff-filter=A','-z',base)))-set(extra)
        if excluded: print(w,'new files excluded',len(excluded),sorted(excluded)[:5])
        diff=patch(root,base,extra)
        (out/f'{w}.patch').write_bytes(diff)
        if diff:
            run(merged,'apply','--check',data=diff)
            run(merged,'apply',data=diff)
        new.extend(extra)
    final=patch(merged,base,new)
    (out/'combined.patch').write_bytes(final)
    if final: print(run(merged,'apply','--stat',data=final).decode())
    else: print('no changes')

def check(out):
    batch=out.parent
    meta=json.loads((batch/'batch.json').read_text())
    root=Path(meta['source'])
    diff=(out/'combined.patch').read_bytes()
    if not diff: raise ValueError('empty patch')
    if run(root,'rev-parse','HEAD').decode().strip()!=meta['head']: raise ValueError('source HEAD changed')
    for item in lines(run(out/'merged','apply','--numstat','-z',data=diff)):
        name=item.split('\t',2)[2]
        p=safe(root,name)
        if run(batch/'snapshot.git','ls-tree','-z',meta['base'],'--',':(literal)'+name):
            if not p.is_file() or p.read_bytes()!=run(batch/'snapshot.git','show',meta['base']+':'+name):
                raise ValueError('source changed: '+name)
        elif p.exists(): raise ValueError('new file already exists: '+name)
    run(root,'apply','--check',data=diff)
    print('checked',root,out/'combined.patch')

def finish(batch):
    """Retire only accepted, detached, clean worktrees from our own scratch repo."""
    import tasks
    if batch.parent!=scratch.area('batches') or batch.resolve()!=batch or not batch.name.startswith('workers-'):
        raise ValueError('not a managed batch')
    repo=batch/'snapshot.git'
    with scratch.batch_lock(batch,exclusive=True):
        meta=json.loads((batch/'batch.json').read_text())
        if (meta.get('batch')!=batch.name or repo.resolve()!=repo
                or meta.get('repo_inode')!=repo.stat().st_ino):
            raise ValueError('batch identity mismatch')
        for route in tasks.RULES:
            for r in tasks.all_records(route):
                if r.get('batch')==str(batch) and r['status']!='accepted':
                    raise ValueError('unaccepted task '+r['uid'])
        roots=[batch/f'w{i+1}' for i in range(meta['count'])]
        roots.extend(batch.glob('review-*/merged'))
        for tree in roots:
            if not tree.exists() and not tree.is_symlink(): continue
            if tree.resolve()!=tree or not tree.is_dir() or (tree/'.git').is_symlink():
                raise ValueError('unexpected worktree path')
            common=run(tree,'rev-parse','--path-format=absolute','--git-common-dir').decode().strip()
            if common!=str(repo) or run(tree,'rev-parse','HEAD').decode().strip()!=meta['base']:
                raise ValueError('foreign worktree or changed HEAD')
            if run(tree,'rev-parse','--abbrev-ref','HEAD').strip()!=b'HEAD':
                raise ValueError('attached branch')
            if run(tree,'status','--porcelain=v1','--ignored','--untracked-files=all'):
                print('retained changes',tree)
                continue
            paths=lines(run(tree,'ls-files','-z'))
            if any(safe(tree,name).read_bytes()!=run(repo,'show',meta['base']+':'+name) for name in paths):
                print('retained hidden changes',tree)
                continue
            run(repo,'worktree','remove',tree)
            print('removed clean worktree',tree)
        print('retained batch metadata and patches',batch)

if __name__=='__main__':
    ap=argparse.ArgumentParser()
    sub=ap.add_subparsers(dest='op',required=True)
    c=sub.add_parser('prepare')
    c.add_argument('count',type=int)
    c.add_argument('extra',nargs='*',help='explicit new files, relative to repository root')
    m=sub.add_parser('merge')
    m.add_argument('batch',type=Path)
    m.add_argument('workers',nargs='+')
    m.add_argument('--include',nargs=2,action='append',default=[],metavar=('WORKER','NEW_FILE'))
    sub.add_parser('check').add_argument('review',type=Path)
    sub.add_parser('finish',help='confirm final acceptance and retire clean worktrees').add_argument('batch',type=Path)
    args=ap.parse_args()
    try:
        if args.op=='finish': finish(args.batch.absolute())
        if args.op=='prepare': print(create(Path.cwd(),args.count,args.extra))
        if args.op=='merge': integrate(args.batch.resolve(),args.workers,args.include)
        if args.op=='check': check(args.review.resolve())
    except (OSError,ValueError) as exc: ap.error(str(exc))
