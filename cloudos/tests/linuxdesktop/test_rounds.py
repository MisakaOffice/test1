from pathlib import Path
import tempfile
import unittest

from assemble import IDS
from verify_rounds import check, require_graphics


class SessionEvidence(unittest.TestCase):
    def test_debian_shell_title_requires_matching_session_and_named_xterm_process(self):
        log = '''DISTRO=Debian GNU/Linux 13 (trixie)
overlay o rw,relatime,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/ram/
root 528 Xorg
Openbox
    0xa0000c "desktop@debian-qa: ~": ("xterm" "XTerm") 484x316+1+20
desktop 657 xterm           xterm -title Debian Desktop QA
dimensions: 1280x800
GRAPHICAL_SESSION_OK
'''
        require_graphics(log, 'debian')
        for missing in ('Debian GNU/Linux 13 (trixie)', 'desktop@debian-qa', 'desktop 657', '-title Debian Desktop QA', '("xterm" "XTerm")'):
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                require_graphics(log.replace(missing, 'other'), 'debian')

    def test_minimal_debian_requires_its_named_xterm_window(self):
        log = 'overlay\n  o rw,relatime,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/ram/\nroot 527 Xorg\nOpenbox\n0xa0000c "Debian Desktop QA": ("xterm" "XTerm")\ndimensions: 1280x800\nGRAPHICAL_SESSION_OK\n'
        require_graphics(log, 'debian')
        for missing in ('"Debian Desktop QA"', '("xterm" "XTerm")'):
            with self.assertRaises(ValueError):require_graphics(log.replace(missing,''), 'debian')

    def test_instance_overlay_graphics_and_shutdown_are_all_required(self):
        host = '10325476-0001-1234-8888-123456789abc'
        instance = IDS['ubuntu']
        log = f'''QA-GRUB once cloudos-linux-{instance}-v0-restore
PROC_CMDLINE=boot=cloudos root=cloudos cloudos.host={host} cloudos.instance={instance} cloudos.mode=restore cloudos.slot=v0
INSTANCE={instance}
MODE=restore
overlay overlay rw,relatime,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/ram/upper
root 123 Xorg
Openbox
"desktop@ubuntu: ~": ("xterm" "XTerm")
dimensions: 1280x800
MARKER_PRIOR=absent
MARKER_WRITE={instance}
GRAPHICAL_SESSION_OK
reboot: Power down
'''
        with tempfile.TemporaryDirectory() as temp:
            path=Path(temp)/'serial.log'
            path.write_text(log)
            self.assertEqual(check(path,'ubuntu','restore',None,host),instance)
            for original, wrong in [('INSTANCE='+instance,'INSTANCE='+IDS['debian']),('overlay overlay','/dev/vda ext4'),('root 123 Xorg',''),('MARKER_PRIOR=absent','MARKER_PRIOR='+instance),(host,'wrong'),('GRAPHICAL_SESSION_OK',''),('Power down','')]:
                with self.subTest(original=original):
                    path.write_text(log.replace(original,wrong))
                    with self.assertRaises(ValueError):check(path,'ubuntu','restore',None,host)
