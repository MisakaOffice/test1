"""Generate probe inputs for a new minimal Debian QA root, not a deployed image."""

import argparse
from pathlib import Path


def create_seed(output):
    source = Path(__file__).resolve().parents[1] / 'ubuntu' / 'probe.sh'
    probe = source.read_bytes().replace(b'\r\n', b'\n')
    header = b'#!/bin/bash\nset -eu\n'
    shutdown = b"        printf 'GRAPHICAL_SESSION_OK\\n'\n        sleep 4\n        systemctl --no-block poweroff\n"
    if not probe.startswith(header) or probe.count(shutdown) != 1:
        raise ValueError('unrecognized graphical probe; review the seed before building')
    probe = probe.replace(header, header + b'exec >>/dev/ttyS0 2>&1\n', 1)
    reboot = b'systemd-run --unit=qa-guest-reboot --on-active=2s --timer-property=AccuracySec=1s /usr/bin/systemctl --no-block reboot'
    probe = probe.replace(shutdown, shutdown.replace(b'systemctl --no-block poweroff', reboot))
    unit = b'''[Unit]
Description=QA visible desktop and guest-initiated reboot
After=display-manager.service
ConditionKernelCommandLine=cloudos.instance
[Service]
Type=simple
StandardInput=null
StandardOutput=journal
StandardError=journal
ExecStart=/usr/local/sbin/cloudos-desktop-proof
[Install]
WantedBy=graphical.target
'''
    output.mkdir(exist_ok=False)
    for name, data in [('probe', probe), ('proof.service', unit)]:
        with (output / name).open('xb') as stream:
            stream.write(data)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('new_seed_directory', type=Path)
    create_seed(parser.parse_args().new_seed_directory)
