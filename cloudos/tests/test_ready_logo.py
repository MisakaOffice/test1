import unittest

from ready_logo import measure, summarize


class ReadyLogoTest(unittest.TestCase):
    def test_ten_rounds_require_both_targets_and_every_sample(self):
        rows = [dict(target=('alpha', 'bravo')[index % 2], phase='seed' if index < 2 else 'restore',
                     clickNs=index, clickToLogoMs=4000) for index in range(10)]
        self.assertTrue(summarize(rows)['preparedGuiTenPass'])
        self.assertFalse(summarize(rows[:9])['preparedGuiTenPass'])
        for changes in [dict(target='bravo'), dict(phase='restore'), dict(clickToLogoMs=5000.01)]:
            self.assertFalse(summarize([{**rows[0], **changes}, *rows[1:]])['preparedGuiTenPass'])
        with self.assertRaises(ValueError):
            summarize(rows + rows)

    def test_upper_bound_and_frame_provenance(self):
        click = dict(before=1000000, after=9000000, error='')
        frame = dict(seq=1, ns=5001000000, file='logo.png')
        frames = [dict(seq=0, ns=100, file='menu.png'), frame]
        result = dict(click=click, errors=[], logo={**frame, 'score': .93}, frames=2)
        self.assertEqual(measure(result, frames), 5000)
        for invalid in [dict(clipped=True), dict(errors=['lost']), dict(logo=None),
                        dict(logo={**frame, 'ns': 5000000000}), dict(frames=3)]:
            with self.assertRaises(ValueError):
                measure({**result, **invalid}, frames)
        frame['ns'] += 1
        result['logo']['ns'] += 1
        self.assertGreater(measure(result, frames), 5000)
