"""Optional Linux GPU runner, disabled unless explicitly configured."""
IDS=None
def grant(ids,cwd,parent=None):
    if ids!=[]: raise ValueError('NVIDIA testing is unavailable on this host')
    return []
def flags():
    return []

from pathlib import Path
if Path(__file__).with_name('gpu_backend.py').is_file():
    import gpu_backend
    if gpu_backend.available():
        IDS,grant,flags=gpu_backend.IDS,gpu_backend.grant,gpu_backend.flags
