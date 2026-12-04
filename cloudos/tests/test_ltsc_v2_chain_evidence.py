import unittest

from ltsc_v2_chain_evidence import check_chain, check_serial


def preboot_layers():
    return [
        {'name': 'base.vhdx', 'data_write_guid': 'base', 'mft_segment': 41},
        {'name': 'version-1.vhdx', 'data_write_guid': 'v1', 'mft_segment': 53,
         'parent_locator_relative': r'.\base.vhdx', 'parent_linkage': 'base'},
        {'name': 'version-2.vhdx', 'data_write_guid': 'v2', 'mft_segment': 54,
         'parent_locator_relative': r'.\version-1.vhdx', 'parent_linkage': 'v1', 'bat_all_zero': True},
        {'name': 'active.vhdx', 'data_write_guid': 'active', 'mft_segment': 55,
         'parent_locator_relative': r'.\version-2.vhdx', 'parent_linkage': 'v2', 'bat_all_zero': True},
    ]


class ChainEvidenceTests(unittest.TestCase):
    def test_rejects_leaf_skipping_version_two(self):
        layers = preboot_layers()
        check_chain(layers, before_boot=True)
        layers[-1].update(parent_locator_relative=r'.\version-1.vhdx', parent_linkage='v1')
        with self.assertRaisesRegex(ValueError, 'active.vhdx.*parent'):
            check_chain(layers, before_boot=True)

    def test_rejects_matching_filename_with_wrong_linkage(self):
        layers = preboot_layers()
        layers[2]['parent_linkage'] = 'base'
        with self.assertRaisesRegex(ValueError, 'version-2.vhdx.*parent'):
            check_chain(layers, before_boot=True)

    def test_rejects_leaf_with_local_payload_before_boot(self):
        layers = preboot_layers()
        layers[-1]['bat_all_zero'] = False
        with self.assertRaisesRegex(ValueError, 'active.vhdx.*empty'):
            check_chain(layers, before_boot=True)
        check_chain(layers, before_boot=False)

    def test_serial_requires_native_vhd_interactive_explorer_and_marker(self):
        passed = ('GUI-NATIVE-20261204-1820 phase=keep result=PASS windows=EnterpriseS 21H2 build=19044.1288 '
                  'ui=zh-CN computer=CL-LTSC-1820 explorerPid=3180 session=1 marker=present nativeVhd=true\n')
        check_serial(passed)
        for source, replacement in (('nativeVhd=true', 'nativeVhd=false'), ('marker=present', 'marker=absent'),
                                    ('session=1', 'session=0'), ('result=PASS', 'result=WAIT_EXPLORER')):
            with self.subTest(source=source), self.assertRaises(ValueError):
                check_serial(passed.replace(source, replacement))


if __name__ == '__main__':
    unittest.main()
