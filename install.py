"""Mac first installation. Back up client files outside watched skill directories."""
import json,hashlib,shutil,os,sys,tempfile,subprocess,time
from pathlib import Path
os.umask(0o077)
h=Path.home()
root=Path(__file__).resolve().parent
build=root/'build'
config=h/'.gemini/config/mcp_config.json'
clients={'codex':h/'.codex/skills/duet','antigravity':h/'.gemini/config/skills/duet'}
runtime=h/'.local/share/duet'
cli=h/'.local/bin/duet'
backups=h/'.local/share/duet-backups'
def sha(data):return hashlib.sha256(data).hexdigest()
def fingerprint(p):
    if p.is_symlink():return os.readlink(p)
    if p.is_file():return sha(p.read_bytes())
    if p.is_dir():return {str(f.relative_to(p)):sha(f.read_bytes()) for f in p.rglob('*') if f.is_file() and 'state' not in f.relative_to(p).parts and '__pycache__' not in f.parts}
    return None
def save(p,data):
    with tempfile.NamedTemporaryFile(dir=p.parent,delete=False) as f:f.write(data)
    os.replace(f.name,p)
def revert(b,paths):
    for name,p in reversed(list(paths.items())):
        if name=='config':save(p,(b/'config').read_bytes())
        else:
            if p.exists() or p.is_symlink():p.rename(b/('restored-'+name))
            if (b/name).exists():shutil.copytree(b/name,p,symlinks=True)
def install(selected):
    full='antigravity' in selected
    if full:
        assert not any(p.exists() or p.is_symlink() for p in (runtime,cli)), 'Existing runtime. Refusing overwrite.'
        from versions import preflight
        modules=preflight(build/'runtime')
        original=config.read_bytes()
        cfg=json.loads(original)
        names=json.loads((root/'contracts/tools.json').read_text())
        for role,route,width in [('sol','direct',4),('astra','review',3)]:
            cfg['mcpServers'][role+'-worker']=dict(command=str(runtime/'tasks.py'),args=['serve',route,'antigravity'],
                env=dict(CODEX_MCP_MAX_CONCURRENCY=str(width),CODEX_MCP_MAX_FINAL='8192',CODEX_MCP_ALLOW_NON_GIT='1'),enabledTools=names)
    codex=fingerprint(h/'.codex/config.toml')
    b=backups/time.strftime('%Y%m%d-%H%M%S')
    b.mkdir(parents=True)
    print('Backup',b,flush=True)
    changed={}
    try:
        if full:
            runtime.parent.mkdir(parents=True,exist_ok=True)
            shutil.copytree(build/'runtime',runtime,ignore=shutil.ignore_patterns('state','__pycache__'))
            changed['runtime']=runtime
            cli.parent.mkdir(parents=True,exist_ok=True)
            cli.symlink_to(runtime/'duet')
            changed['cli']=cli
            assert config.read_bytes()==original
            (b/'config').write_bytes(original)
            save(config,(json.dumps(cfg,indent=2,ensure_ascii=False)+'\n').encode())
            changed['config']=config
            for _ in range(2):subprocess.run([sys.executable,'-B',root/'tests/check.py','--installed'],check=True)
            for cmd in [['tasks','--client','antigravity','direct','list'],['handoff','--help'],['workspace','--help'],['scratch','--help']]:
                if cmd[0] in ('workspace','handoff') and cmd[0] not in modules:continue
                subprocess.run([cli,*cmd],check=True,stdout=subprocess.DEVNULL)
        for name in selected:
            p=clients[name]
            assert not p.is_symlink()
            src=build/name/'duet'
            assert (src/'SKILL.md').exists()
            p.parent.mkdir(parents=True,exist_ok=True)
            if p.exists():p.rename(b/name)
            changed[name]=p
            shutil.copytree(src,p)
            assert fingerprint(p)==fingerprint(src)
        assert fingerprint(h/'.codex/config.toml')==codex
        (b/'manifest.json').write_text(json.dumps({k:fingerprint(v) for k,v in changed.items()}))
        print('Verified',list(changed),'Codex config unchanged')
    except BaseException:
        revert(b,changed)
        raise
if __name__=='__main__':
    args=sys.argv[1:]
    if len(args)==2 and args[0]=='rollback':
        b=backups/args[1]
        assert b.resolve().parent==backups.resolve() and b.name.replace('-','').isdigit()
        m=json.loads((b/'manifest.json').read_text())
        paths={**clients,'config':config,'runtime':runtime,'cli':cli}
        for key,value in m.items():assert fingerprint(paths[key])==value,'modified after install: '+key
        if 'runtime' in m:
            assert not list((runtime/'state').glob('*/*/jobs/*/task.jsonl')),'Worker records present. Preserve history and check active jobs before rollback.'
        revert(b,{k:paths[k] for k in m})
    else:
        names=args or list(clients)
        assert set(names)<=clients.keys() and len(set(names))==len(names)
        install(names)
