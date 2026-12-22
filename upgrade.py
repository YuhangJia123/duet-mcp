"""Additive Mac upgrade. Never touch task state, client configs or local overrides."""
from install import (backups,build,clients,runtime,cli,config,save,fingerprint,os,
                     sys,shutil,tempfile,time,json,subprocess,root)
from versions import preflight

def replace(src,dst):
    with tempfile.NamedTemporaryFile(dir=dst.parent,delete=False) as tmp:
        tmp.write(src.read_bytes())
        os.fchmod(tmp.fileno(),src.stat().st_mode & 0o700)
    os.replace(tmp.name,dst)

def upgrade(tag):
    b=backups/tag
    if not tag.replace('-','').isdigit() or b.resolve().parent!=backups.resolve():sys.exit('Invalid backup')
    manifest=b/'manifest.json'
    original=manifest.read_bytes()
    old=json.loads(original)
    paths={**clients,'runtime':runtime,'cli':cli,'config':config}
    for key,value in old.items():
        if fingerprint(paths[key])!=value:sys.exit('Local changes detected: '+key)
    preflight(build/'runtime')
    patch=b/('before-'+time.strftime('%Y%m%d-%H%M%S'))
    patch.mkdir()
    (patch/'manifest.json').write_bytes(original)
    changed=[]
    expected=old.copy()
    try:
        for key,src in [('runtime',build/'runtime'),('antigravity',build/'antigravity/duet')]:
            files=fingerprint(src)
            if not old[key].keys()<=files.keys():sys.exit('Refuse module removal during additive upgrade')
            expected[key]=files
            for name,digest in files.items():
                if old[key].get(name)==digest:continue
                dst=paths[key]/name
                if dst.is_symlink() or fingerprint(dst)!=old[key].get(name):sys.exit('Changed file '+name)
                copy=patch/key/name
                if dst.exists():
                    copy.parent.mkdir(exist_ok=True,parents=True)
                    shutil.copy2(dst,copy)
                replace(src/name,dst)
                changed.append((copy,dst))
        for key,value in expected.items():
            if fingerprint(paths[key])!=value:sys.exit('Unexpected change: '+key)
        for args in [['doctor'],['research','envs'],['cc-switch'],['workspace','--help'],['handoff','--help']]:
            subprocess.run([cli,*args],check=True,stdout=subprocess.DEVNULL)
        subprocess.run([sys.executable,'-B',root/'tests/check.py','--installed'],check=True)
        save(manifest,json.dumps(expected).encode())
    except BaseException:
        for copy,dst in reversed(changed):
            if copy.exists():replace(copy,dst)
            else:dst.rename(patch/('added-'+dst.name))
        save(manifest,original)
        raise
    print('Verified',len(changed),'files, previous versions in',patch)
if __name__=='__main__':upgrade(sys.argv[1])
