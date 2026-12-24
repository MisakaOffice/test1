import unittest

from run_guest import LIVE_FRAME_SHA256, live_return


class ReturnEvidence(unittest.TestCase):
    def test_reference_requires_independent_default_dispatch(self):
        default = b'QA-GRUB fallback cloudosQA-GRUB fallback cloudos\n'
        self.assertTrue(live_return(default, LIVE_FRAME_SHA256))
        self.assertFalse(live_return(default + b'QA-GRUB once other', LIVE_FRAME_SHA256))
        self.assertFalse(live_return(default, '0' * 64))
        self.assertFalse(live_return(b'Kernel command line: boot=live', LIVE_FRAME_SHA256))
