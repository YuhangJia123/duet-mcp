"""Report presence only. The Codex CLI owns provider resolution."""
from pathlib import Path
if __name__=='__main__':
    print('CC Switch directory:', 'present' if (Path.home()/'.cc-switch').is_dir() else 'not found')
    print('Worker provider: local Codex CLI. No credentials imported.')
