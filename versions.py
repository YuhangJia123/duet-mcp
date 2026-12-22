"""Bootstrap with the system Python, without touching project environments."""
import os,sys,shutil,subprocess,re,platform,json
from pathlib import Path

def bootstrap():
    if sys.version_info >= (3,9):return
    for path in [shutil.which('python3'),'/opt/homebrew/bin/python3','/usr/local/bin/python3',Path.home()/'miniconda3/bin/python3']:
        if path and os.access(path,os.X_OK) and subprocess.call([path,'-I','-B','-c','import sys;sys.exit(sys.version_info < (3,9))'])==0:
            os.execv(path,[str(path),'-B',*sys.argv])
    sys.exit('Duet MCP requires Python 3.9 or newer. Run build.py with a newer Python.')
def go_minimum():
    mod=(Path(__file__).parent/'mcp/native/go.mod').read_text()
    return re.search(r'^go ([\d.]+)$',mod,re.M)[1]
def check_go(version):
    match=re.fullmatch(r'go(\d+\.\d+(?:\.\d+)?)',version)
    if not match or tuple(map(int,match[1].split('.')))<tuple(map(int,go_minimum().split('.'))):
        sys.exit('Build needs Go '+go_minimum()+' or newer. Detected '+version)
def preflight(d):
    info=json.loads((d/'modules.json').read_text())
    check_go(info['go'])
    if info['machine']!=platform.machine() or info['platform']!=sys.platform:sys.exit('Rebuild for this machine.')
    subprocess.run([info['python'],'-I','-B','-c','import sys;sys.exit(sys.version_info<(3,9))'],check=True)
    subprocess.run([d/'duet','doctor'],check=True)
    return info['modules']
