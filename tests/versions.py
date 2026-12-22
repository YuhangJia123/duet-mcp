from pathlib import Path
import os,sys,subprocess,tempfile,json
d=Path(__file__).resolve().parents[1]/'build/runtime'
with tempfile.TemporaryDirectory() as tmp:
    env=dict(PATH='/usr/bin:/bin',DUET_TEST_DIR=tmp,CUDA_VISIBLE_DEVICES='fake')
    for exe in sys.argv[1:] or [sys.executable]:
        env['DUET_PROJECT_PYTHON']=exe
        out=subprocess.check_output([d/'project-python','-c','import sys,json; print(json.dumps([sys.version.split()[0],sys.argv[1:]]))','two words','*'],env=env)
        version,argv=json.loads(out)
        assert argv==['two words','*']
        print('PASS project Python',version)
    for key in env.keys()-{'PATH'}:
        assert subprocess.run([d/'project-python','-c','pass'],env={k:v for k,v in env.items() if k!=key},stderr=subprocess.DEVNULL).returncode!=0
    print('PASS missing settings rejected')
