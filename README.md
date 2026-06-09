# TCI Cloud Desktop MVP

This repository contains the single-classroom TCI cloud desktop MVP.

## Modules

- `server`: Go + Gin + SQLite management server.
- `admin-client`: Electron + Vue 3 + Ant Design Vue administrator client.
- `guestool`: Go agent and simulator for managed terminals.
- `cloudos`: Debian live-build based CloudOS planning, installer, and materialization scripts.
- `docs`: Design specifications and implementation notes.

## Local Tool Notes

On this workstation, PowerShell may not resolve Git or npm through PATH. Use these commands when needed:

```powershell
$env:Path='C:\Program Files\Git\cmd;C:\Program Files\nodejs;'+$env:Path
& 'C:\Program Files\Git\cmd\git.exe' --version
& 'C:\Program Files\nodejs\npm.cmd' --version
```
