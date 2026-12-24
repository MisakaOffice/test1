"""Verify real graphical-session evidence across a fresh pool's alternating restore/persist boots."""

import argparse
import json
from pathlib import Path
import re

from assemble import IDS


def require_graphics(log, distro):
    if not re.search(r'^overlay\s+(?:overlay|overla|o)\s+rw,relatime,lowerdir=/run/cloudos-root/lower,upperdir=/run/',log,re.M) or not re.search(r'^\s*(?:desktop|root)\s+[^\n]*\bXorg\b',log,re.M):
        raise ValueError('missing overlay root or X server process')
    if distro == 'ubuntu':
        window = '("xterm" "XTerm")' in log
    else:
        shell_title = ('DISTRO=Debian GNU/Linux 13 (trixie)' in log
                       and re.search(r'^\s*0x[0-9a-fA-F]+ "desktop@debian-qa: ~": \("xterm" "XTerm"\)', log, re.M)
                       and re.search(r'^desktop\s+\d+\s+xterm\s+xterm -title Debian Desktop QA\s*$', log, re.M))
        window = distro == 'debian' and ('"Debian Desktop"' in log or '"Debian Desktop QA": ("xterm" "XTerm")' in log or shell_title)
    if not window or not all(needle in log for needle in ('Openbox', 'dimensions:', 'GRAPHICAL_SESSION_OK')):
        raise ValueError('missing window manager, desktop window or graphical-session proof')


def check(path, distro, mode, prior, host):
    log = path.read_text(errors='replace').replace('\r','')
    entry = 'cloudos-linux-'+IDS[distro]+'-v0-'+mode
    after = log.partition('QA-GRUB once '+entry)[2]
    if not after or 'QA-GRUB fallback' in after or 'CLOUDOS_ROOT_REFUSED' in after:
        raise ValueError('wrong firmware selection or refused root: '+str(path))
    cmd = re.search(r'^PROC_CMDLINE=(.*)$',after,re.M)
    required = {'boot=cloudos','root=cloudos','cloudos.host='+host,'cloudos.instance='+IDS[distro],'cloudos.mode='+mode,'cloudos.slot=v0'}
    if not cmd or not required.issubset(cmd[1].split()):
        raise ValueError('no matching userspace command line: '+str(path))
    require_graphics(after, distro)
    for field, value in [('INSTANCE',IDS[distro]),('MODE',mode)]:
        if re.findall('^'+field+r'=(\S+)$',after,re.M) != [value]:raise ValueError('incorrect observed '+field+': '+str(path))
    if 'Power down' not in after: raise ValueError('missing shutdown: '+str(path))
    markers = ('PREVIOUS_MARKER','CURRENT_MARKER') if distro=='debian' else ('MARKER_PRIOR','MARKER_WRITE')
    values=[]
    for key in markers:
        matches=re.findall('^'+key+r'=(\S+)$',after,re.M)
        if len(matches)!=1:raise ValueError('missing or ambiguous '+key+': '+str(path))
        values.append(matches[0])
    expected=prior or ('none' if distro=='debian' else 'absent')
    if values[0]!=expected or (distro=='debian' and not re.fullmatch('[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}',values[1])) or (distro=='ubuntu' and values[1]!=IDS[distro]):raise ValueError('session marker mismatch: '+str(path))
    return values[1]


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('evidence',type=Path);args=parser.parse_args();stored={};report=[]
    host=json.loads((args.evidence/'ids.json').read_bytes())['part']
    for index,mode in enumerate(('restore','persist','restore','persist')):
        for distro in IDS:
            path=args.evidence/f'{index}-{distro}-{mode}'/'serial.log'; current=check(path,distro,mode,stored.get(distro) if mode=='persist' else None,host)
            if mode=='persist':stored[distro]=current
            report.append({'source':str(path),'distro':distro,'mode':mode,'write':current})
    print(json.dumps(report,indent=2))


if __name__=='__main__':main()
