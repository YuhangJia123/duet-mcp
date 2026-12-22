"""Antigravity transport. Local sockets with mutual UID checks."""
import asyncio as aio
import fcntl
import hashlib
import itertools
import json
import os
from pathlib import Path
import socket
import struct
import subprocess
import sys
import threading

HERE = Path(__file__).resolve().parent
LIMIT = 32 * 1024 * 1024


def address(route):
    policy = sorted((k,v) for k,v in os.environ.items() if k.startswith('CODEX_MCP_'))
    scope = json.dumps([str(HERE),str(Path.home()),route,policy])
    if sys.platform=='darwin':
        import scratch
        folder=scratch.private(Path('/tmp').resolve()/f'duet-sockets-{os.getuid()}')
        return str(folder/hashlib.sha256(scope.encode()).hexdigest()[:32])
    return '\0duet-ag-' + str(os.getuid()) + '-' + hashlib.sha256(scope.encode()).hexdigest()


def trusted(sock):
    if sys.platform=='darwin':
        import ctypes
        uid,gid=ctypes.c_uint(),ctypes.c_uint()
        rc=ctypes.CDLL(None).getpeereid(sock.fileno(),ctypes.byref(uid),ctypes.byref(gid))
        return rc==0 and uid.value==os.getuid()
    return struct.unpack('3i',sock.getsockopt(socket.SOL_SOCKET,socket.SO_PEERCRED,12))[1] == os.getuid()


def verified_init(route,request,sock):
    """Legacy residents may cache a duplicate-init error. Verify the live
    transport, then negotiate with an isolated copy of the same tool server."""
    import tempfile
    check=dict(jsonrpc='2.0',id='duet-handshake',method='tools/list',params={})
    sock.settimeout(10)
    try:
        sock.sendall(json.dumps(check).encode()+b'\n')
        with sock.makefile('rb') as pipe:
            reply=json.loads(pipe.readline(LIMIT))
        if reply.get('id')!=check['id']:raise ValueError('unexpected handshake reply')
        names={t['name'] for t in reply['result']['tools']}
        if not {'codex_run','codex_time','codex_watch','codex_summary'}<=names:
            raise ValueError('unexpected Worker service')
    finally:sock.settimeout(None)
    with tempfile.TemporaryDirectory(prefix='duet-init-') as td:
        env=dict(os.environ,DUET_PROBE_DIR=td)
        cmd=[sys.executable,'-B',str(HERE/'tasks.py'),'serve',route,'antigravity']
        import select
        with subprocess.Popen(cmd,stdin=subprocess.PIPE,stdout=subprocess.PIPE,env=env) as proc:
            try:
                proc.stdin.write(json.dumps(request).encode()+b'\n')
                proc.stdin.flush()
                if not select.select([proc.stdout],[],[],10)[0]:raise TimeoutError('init probe')
                reply=json.loads(proc.stdout.readline(LIMIT))
            finally:
                proc.stdin.close()
                try:proc.wait(timeout=4)
                except subprocess.TimeoutExpired:proc.terminate()
        if reply.get('id')!=request['id'] or 'result' not in reply:
            raise ValueError('failed to negotiate MCP version')
        return reply


def recovery(route):
    """Snapshot only live or recently completed tickets. Never submit a job."""
    import relay
    from tasks import outcome
    root=HERE/'state'/route
    worker='sol' if route=='direct' else 'astra'
    jobs=relay.Jobs(root,'antigravity',worker,None)
    rows=jobs.read()
    items=[]
    for name,row in sorted(rows.items(),key=lambda item:item[1]['created'],reverse=True):
        if row.get('ended') and len(items)>=4:continue
        rec=jobs.local(name,row)
        if not rec or rec.get('status') in ('retired','accepted'):continue
        code=outcome(rec)
        live=code in ('RUNNING','WAITING')
        if not live and len(items)>=4:continue
        ticket=f"{name}@{row['created']}"
        text=f"{ticket} {code} uid={rec['uid']}"
        if live:
            text+=' '+relay.clock_text(rec,code)
            try:relay.restore_listener(HERE/'state',ticket)
            except OSError: text+=' check_listener'
        else:
            cache=root/'antigravity'/'listeners'/(name+'.json')
            if cache.is_file():
                saved=json.loads(cache.read_text())
                if saved.get('ticket')==ticket:text+=' summary_ready'
        items.append(text)
    return items


def handshake(route,sock):
    # Finish the first exchange before enabling duplex forwarding. Never
    # replay a tools/call, even when the reply was lost.
    stream=os.fdopen(os.dup(0),'rb')
    line=stream.readline(LIMIT)
    if not line:return stream
    request=json.loads(line)
    sock.sendall(line)
    if request.get('method')!='initialize' or 'id' not in request:return stream
    sock.settimeout(20)
    try:
        with sock.makefile('rb') as pipe:
            reply=json.loads(pipe.readline(LIMIT))
    finally:sock.settimeout(None)
    if reply.get('id')!=request['id']:raise ValueError('initialize id mismatch')
    if reply.get('error',{}).get('message')=='duplicate "initialize" received':
        reply=verified_init(route,request,sock)
    if 'result' in reply:
        result=reply['result']
        result['instructions']=result.get('instructions','')+'\n'+GUIDE
        try:
            recent=recovery(route)
            if recent:result['instructions']+='\nReconnect snapshot (verify current status and ownership before acting):\n'+'\n'.join(recent)
        except (OSError,ValueError,KeyError,TypeError):
            print('Snapshot unavailable. Check codex_list.',file=sys.stderr)
    print(json.dumps(reply),flush=True)
    return stream


GUIDE=('On reconnect match original UID and cwd. Reuse the current chat listener or subscribe '
       'with ~/.local/bin/duet listen <ticket>. For finished jobs read codex_summary with job and uid. '
       'Never resubmit on disconnect.')


def present(msg):
    result=msg.get('result')
    if not isinstance(result,dict):return msg
    for tool in result.get('tools',[]):
        if tool['name']=='codex_run':
            field=tool['inputSchema']['properties']['timeout_sec']
            if field.get('minimum')==0 and field.get('maximum',0)>7200:
                from relay import WORKER_TIME_HELP
                field['description']=WORKER_TIME_HELP
        elif tool['name']=='codex_time':
            tool['description']=tool['description'].replace('on this connection','on this same backend, including after reconnect')
    return msg


def connect(route):
    addr = address(route)
    directory = HERE/'state'/route/'antigravity'
    directory.mkdir(mode=0o700,parents=True,exist_ok=True)
    with (directory/'resident.lock').open('a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX)
        sock = socket.socket(socket.AF_UNIX)
        try:
            sock.connect(addr)
        except (ConnectionRefusedError,FileNotFoundError):
            if sys.platform=='darwin' and Path(addr).is_socket():
                Path(addr).unlink()
            # Bind before launching so simultaneous reconnects join one service.
            with socket.socket(socket.AF_UNIX) as listener, (directory/'resident.log').open('ab') as err:
                listener.bind(addr)
                listener.listen(32)
                subprocess.Popen([sys.executable,'-B',__file__,route,str(listener.fileno())],
                    pass_fds=(listener.fileno(),),start_new_session=True,stdin=subprocess.DEVNULL,
                    stdout=subprocess.DEVNULL,stderr=err,cwd=Path.home())
                sock.connect(addr)
        if not trusted(sock):raise PermissionError('unexpected resident owner')
    stream=handshake(route,sock)
    def upload():
        try:
            for line in stream:
                msg=json.loads(line)
                params=msg.get('params') or {}
                if msg.get('method')=='tools/call' and params.get('name')=='codex_run':
                    args=params.setdefault('arguments',{})
                    args['cwd']=os.path.abspath(args.get('cwd') or '.')
                sock.sendall(json.dumps(msg).encode()+b'\n')
        except (OSError,ValueError,TypeError,AttributeError):
            pass
        finally:
            try:sock.shutdown(socket.SHUT_WR)
            except OSError:pass
    threading.Thread(target=upload,daemon=True).start()
    try:
        with sock.makefile('rb') as pipe:
            for line in pipe:
                msg=json.loads(line)
                if msg.get('method') is None:present(msg)
                print(json.dumps(msg),flush=True)
    except (BrokenPipeError,ConnectionResetError):
        return 1
    finally:sock.close()
    return 0


class Service:
    def __init__(self,backend):
        self.backend=backend
        self.ids=itertools.count(1)
        self.pending={}
        self.clients=set()
        self.init=None
        self.ready=aio.Event()
        self.progress={}
        self.initial_id=None
        self.started=False

    async def request(self,msg,w):
        method=msg.get('method')
        if method=='initialize' and self.initial_id is not None:
            await aio.wait_for(self.ready.wait(),15)
            w.write(json.dumps(dict(self.init,id=msg['id'])).encode()+b'\n')
            await w.drain()
            return
        if method=='notifications/initialized':
            if self.started:return
            self.started=True
        params=msg.get('params') or {}
        if method=='notifications/cancelled':
            rid=params.get('requestId')
            for key,(owner,original,_) in self.pending.items():
                if owner is w and original==rid:
                    params['requestId']=key
                    break
            else:return
        if 'id' in msg:
            key=next(self.ids)
            if method=='initialize':self.initial_id=key
            meta=params.get('_meta') or {}
            token=meta.get('progressToken')
            if token is not None:
                meta['progressToken']=key
                self.progress[key]=(w,token)
            self.pending[key]=(w,msg['id'],method)
            msg['id']=key
        self.backend.stdin.write(json.dumps(msg).encode()+b'\n')
        await self.backend.stdin.drain()

    async def client(self,r,w):
        self.clients.add(w)
        try:
            if not trusted(w.get_extra_info('socket')):return
            while line:=await r.readline():
                await self.request(json.loads(line),w)
        except (OSError,ValueError,TypeError,KeyError,AttributeError,aio.TimeoutError):
            pass
        finally:
            self.clients.discard(w)
            for key,(owner,_,_) in list(self.pending.items()):
                if owner is w:
                    self.pending.pop(key)
                    self.progress.pop(key,None)
            w.close()

    async def responses(self):
        while line:=await self.backend.stdout.readline():
            msg=json.loads(line)
            key=msg.get('id')
            if key==self.initial_id and key is not None and not self.ready.is_set():
                self.init=msg
                self.ready.set()
                msg=msg.copy()
            if key is not None:
                dest=self.pending.pop(key,None)
                self.progress.pop(key,None)
                if not dest:continue
                w,msg['id'],_=dest
            elif msg.get('method')=='notifications/progress':
                params=msg['params']
                dest=self.progress.get(params.get('progressToken'))
                if not dest:continue
                w,params['progressToken']=dest
            else:continue
            if w.is_closing():continue
            if w.transport.get_write_buffer_size()>LIMIT:
                w.close()
                continue
            try:w.write(json.dumps(msg).encode()+b'\n')
            except OSError:w.close()


async def main(route,listener):
    backend=await aio.create_subprocess_exec(sys.executable,'-B',str(HERE/'tasks.py'),
        'ag-backend',route,'antigravity',stdin=aio.subprocess.PIPE,stdout=aio.subprocess.PIPE,limit=LIMIT)
    service=Service(backend)
    async with await aio.start_unix_server(service.client,sock=listener,limit=LIMIT) as server:
        try:await service.responses()
        finally:
            backend.stdin.close()
            for w in service.clients:w.close()
            await backend.wait()


if __name__=='__main__':
    os.umask(0o077)
    aio.run(main(sys.argv[1],socket.socket(fileno=int(sys.argv[2]))))
