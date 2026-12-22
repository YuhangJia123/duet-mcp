"""Inspect local Conda environments without activating them or modifying the shell."""
import json,sys,subprocess
from pathlib import Path

def environments():
    conda=json.loads(Path(__file__).with_name('host.json').read_text()).get('conda')
    if not conda or not Path(conda).is_file():
        sys.exit('Conda unavailable. Configure conda in host.json.')
    data=subprocess.check_output([conda,'env','list','--json'],timeout=20)
    for prefix in json.loads(data)['envs']:
        python=Path(prefix)/'bin/python'
        print(prefix, python if python.is_file() else '(no Python)',sep='\t')

if __name__=='__main__':
    if sys.argv[1:]!=['envs']:sys.exit('duet research envs')
    environments()
