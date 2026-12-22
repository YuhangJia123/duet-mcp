from pathlib import Path
import sys,os,shutil,json,subprocess
base=Path(__file__).resolve().parent
out=base/'build'
import argparse,platform,tempfile,re
from versions import bootstrap,check_go,preflight
extensions=base/'mcp/extensions'

def runtime(modules):
    bootstrap()
    native=base/'mcp/native'
    if not shutil.which('go'):sys.exit('Go is required to build the MCP from source')
    version=subprocess.check_output(['go','env','GOVERSION'],cwd=native,text=True).strip()
    check_go(version)
    d=out/'runtime'
    d.mkdir(mode=0o700,parents=True)
    sources=[base/'mcp/runtime']+[extensions/m for m in modules]
    for f in (f for src in sources for f in src.rglob('*')):
        if not f.is_file() or '__pycache__' in f.parts:continue
        owner=next(src for src in sources if f.is_relative_to(src))
        target=d/f.relative_to(owner)
        target.parent.mkdir(mode=0o700,parents=True,exist_ok=True)
        if target.exists():raise ValueError('duplicate module file '+str(target))
        s=f.read_text(encoding='utf-8')
        if s.startswith('#!/bin/sh'):
            subprocess.run(['/bin/sh','-n',f],check=True)
            shutil.copyfile(f,target)
            target.chmod(0o700)
            continue
        if s.startswith('#!'):s='#!'+sys.executable+' -B\n'+s.split('\n',1)[1]
        if f.suffix=='.py':compile(s,f.name,'exec')
        target.write_text(s,encoding='utf-8')
        target.chmod(0o700 if s.startswith('#!') else 0o600)
    for role in ('sol','astra'):shutil.copy2(d/'worker.py',d/(role+'-worker-codex'))
    cli=shutil.which('codex')
    if not cli:raise SystemExit('Mac Codex CLI missing')
    cfg=dict(cli=cli,sol=None,astra=None)
    if 'research' in modules:cfg['conda']=shutil.which('conda')
    if 'gpu' in modules:cfg['gpu']=None
    (d/'host.json').write_text(json.dumps(cfg,indent=2))
    info=dict(modules=modules,python=sys.executable,go=version,machine=platform.machine(),platform=sys.platform)
    (d/'modules.json').write_text(json.dumps(info,indent=2))
    subprocess.run(['go','build','-trimpath','-o',d/'codex-mcp-time','.'],cwd=base/'mcp/native',check=True)


def skill(client,modules):
    import re
    src=base/'skill/adapters'/client
    dst=out/client/'duet'
    shutil.copytree(src,dst,dirs_exist_ok=True)
    p=dst/'SKILL.md'
    s=p.read_text()
    for key in ('dispatch','review'):
        s=s.replace('{{'+key+'}}',(base/'skill/common'/(key+'.md')).read_text().strip())
    if client=='antigravity':
        ref=dst/'references/workers.md'
        w=ref.read_text()
        if 'handoff' not in modules:
            s=re.sub('^- 仅本次 Worker.*','- 本安装未启用故障交接。报告故障并等待恢复，禁止自行转派。',s,flags=re.M).replace('和 `handoff_v1` 标志','')
            w=re.sub(r'### 故障与交接.*?(?=## 4\.)','',w,flags=re.S)
            (dst/'references/handoff.md').unlink()
        if 'workspace' not in modules:
            s=re.sub('^同目录.*','写入任务串行执行。',s,flags=re.M)
            w=re.sub(r'(## [24]\. [^\n]+).*?(?=## [35]\.)',r'\1\n\n未安装工作树模块。写入任务串行执行。\n\n',w,flags=re.S)
            w=re.sub('^2. [*][*]工作树.*','',w,flags=re.M).replace('并行写入先准备独立工作树。','写入任务串行执行。')
        if 'research' in modules:s+='\n需要科研环境时用 `~/.local/bin/duet research envs` 查看解释器，按项目要求选择。\n'
        if 'gpu' in modules:
            s=s.replace('本机未提供 NVIDIA 测试。','仅当工具声明 gpu_ids 且用户授权时才派实卡测试。')
            s+='\n用户要求配置 GPU 时，先读[接入说明](references/gpu.md)。\n'
            shutil.copy2(base/'skill/optional/gpu.md',dst/'references/gpu.md')
        ref.write_text(w)
    p.write_text(s)
    for f in dst.rglob('*.md'):
        text=f.read_text()
        assert not re.search(r'(tasks|workspace|duet_handoff|scratch)\.py\b|/home/|UCAS8|\{\{',text),f
        if client=='codex':assert not re.search('codex_run|sol-worker|astra-worker|MCP|.local/bin',text)
        for link in re.findall(r'\]\(([^)]+)\)',text):
            name,_,anchor=link.partition('#')
            target=f.parent/name if name else f
            assert target.is_file(),link
            if anchor:assert anchor in [r.lstrip('# ').replace('.','').replace(' ','-') for r in target.read_text().splitlines() if r.startswith('#')],link
if __name__=='__main__':
    parser=argparse.ArgumentParser()
    parser.add_argument('clients',nargs='*')
    parser.add_argument('--with',dest='modules',default='all')
    args=parser.parse_args()
    clients=args.clients or ['codex','antigravity']
    if not set(clients)<={'codex','antigravity'}:parser.error('unknown client')
    available=sorted(p.name for p in extensions.iterdir() if p.is_dir() and not p.name.startswith('_'))
    modules={'all':available,'none':[]}.get(args.modules,args.modules.split(','))
    if not set(modules)<=set(available):parser.error('choose from '+', '.join(available))
    if "antigravity" in clients:bootstrap()
    dest=out
    dest.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=dest) as tmp:
        out=Path(tmp)
        if 'antigravity' in clients:
            runtime(modules)
            preflight(out/'runtime')
        for client in clients:skill(client,modules)
        for item in list(out.iterdir()):
            target=dest/item.name
            if target.exists():target.rename(out/('old-'+item.name))
            item.rename(target)
    print('Built',clients)
