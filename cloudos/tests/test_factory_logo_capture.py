import hashlib
import json
import struct
import subprocess
import tempfile
import time
import unittest
import zlib
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import factory_logo_capture as capture


def png(pixels):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    return (capture.PNG_SIGNATURE + chunk(b"IHDR", struct.pack(">IIBBBBB", len(pixels), 1, 8, 0, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(b"\0" + pixels)) + chunk(b"IEND", b""))


class CaptureTests(unittest.TestCase):
    def test_exact_window_requires_unique_match_and_vmware_process(self):
        windows = [(10, "QA VM - VMware Workstation"), (20, "QA VM"), (30, "QA VM snapshot")]
        self.assertEqual(capture.exact_window(windows, "QA VM", lambda handle: handle == 20), 20)
        for candidates, title, verify in ((windows, "QA", lambda handle: True),
                                          (windows + [(40, "QA VM")], "QA VM", lambda handle: True),
                                          (windows, "QA VM", lambda handle: False)):
            with self.subTest(title=title, candidates=candidates), self.assertRaises(capture.CaptureError):
                capture.exact_window(candidates, title, verify)

    def test_crop_must_fit_the_verified_window_without_ambiguous_origin(self):
        self.assertEqual(capture.window_crop((800, 600), ((100, 100, 900, 700), (92, 92, 908, 708)),
                                             (110, 130, 890, 690)), (10, 30, 790, 590))
        for bounds in (((100, 100, 900, 700), (102, 100, 902, 700)), ((100, 100, 800, 700),)):
            with self.assertRaises(capture.CaptureError):
                capture.window_crop((800, 600), bounds, (110, 130, 790, 690))
        with self.assertRaises(capture.CaptureError):
            capture.window_crop((800, 600), ((100, 100, 900, 700),), (90, 130, 890, 690))

    def test_screen_guard_rejects_full_window_overlap_even_outside_console(self):
        window = (100, 100, 900, 700)
        capture.guard_screen(window, [(0, 0, 100, 720)], True, True)
        for foreground, on_screen, above in ((False, True, []), (True, False, []), (True, True, [(100, 100, 110, 110)])):
            with self.subTest(foreground=foreground, on_screen=on_screen, above=above), self.assertRaises(capture.CaptureError):
                capture.guard_screen(window, above, foreground, on_screen)

    def test_screen_is_default_and_wgc_cannot_issue_an_sla_click(self):
        argv = ["--output", "new", "--run-id", "qa-01", "--attempt-id", "keep-cold-01",
                "--mode", "keep", "--vm-title", "Exact title"]
        self.assertEqual(capture.parse_args(argv).backend, "screen")
        self.assertEqual(capture.parse_args(argv + ["--backend", "auto"]).backend, "screen")
        with self.assertRaises(SystemExit), patch("sys.stderr") as error:
            capture.parse_args(argv + ["--backend", "wgc", "--click-argv", "pointer.exe"])
        self.assertIn("diagnostic", "".join(call.args[0] for call in error.write.call_args_list))

    def test_pointer_runs_original_argv_once_and_returns_host_bounds(self):
        argv = [r"C:\Python\python.exe", "pointer.py", "keep-start", "110", "210"]
        with patch.object(capture.subprocess, "run") as run:
            click = capture.run_pointer(argv, timeout=1)
        self.assertIs(run.call_args.args[0], argv)
        self.assertIs(run.call_args.kwargs["shell"], False)
        self.assertIs(run.call_args.kwargs["check"], True)
        self.assertLessEqual(click["lowerNs"], click["upperNs"])
        self.assertLessEqual(click["utcBeforeNs"], click["utcAfterNs"])
        with patch.object(capture.subprocess, "run", side_effect=subprocess.TimeoutExpired(argv, 1)), self.assertRaises(capture.CaptureError):
            capture.run_pointer(argv, timeout=1)

    def test_target_checks_console_identity_without_wgc_foreground_requirement(self):
        win = Mock()
        win.handles.side_effect = lambda parent=None: [20] if parent is None else [21]
        win.title.return_value = "Exact title"
        win.pid.return_value = 200
        win.GetAncestor.return_value = 20
        win.IsWindowVisible.return_value = True
        win.IsIconic.return_value = False
        win.cloaked.return_value = False
        win.GetParent.return_value = 22
        win.class_name.side_effect = {21: "MKSEmbedded", 22: "VMware.GuestWindow"}.__getitem__
        win.extended_rect.return_value = (100, 100, 700, 500)
        win.window_rect.return_value = (92, 92, 708, 508)
        win.client_rect.return_value = (110, 130, 690, 490)
        target = capture.Target(win, "Exact title", refocus=False)
        self.assertEqual(target.check()[1], (110, 130, 690, 490))
        win.GetForegroundWindow.assert_not_called()
        win.GetForegroundWindow.return_value = 40
        win.on_monitor.return_value = True
        win.above.return_value = []
        with self.assertRaisesRegex(capture.CaptureError, "foreground"):
            target.check(screen=True)
        win.client_rect.return_value = (111, 130, 690, 490)
        self.assertEqual(target.check()[1], (111, 130, 690, 490))
        win.title.return_value = "Other VM"
        with self.assertRaisesRegex(capture.CaptureError, "title changed"):
            target.check()

    def test_screen_read_is_discarded_on_guard_failure_after_grab(self):
        target, grabber = Mock(), Mock()
        console = (10, 20, 12, 23)
        target.check.side_effect = [(None, console), capture.CaptureError("focus lost")]
        source = capture.ScreenSource(target, 60, grabber)
        with self.assertRaisesRegex(capture.CaptureError, "focus lost"):
            source.sample(0.02)
        grabber.grab.assert_called_once_with(console)

    def test_reboot_resize_is_allowed_between_grabs_not_during_one(self):
        target, grabber = Mock(), Mock()
        outer = ((0, 0, 20, 30), (0, 0, 20, 30))
        first, second = (0, 0, 2, 3), (0, 0, 3, 2)
        target.check.side_effect = [(outer, first), (outer, first), (outer, second), (outer, second),
                                    (outer, second), (outer, first)]
        grabber.grab.side_effect = [SimpleNamespace(size=(2, 3), rgb=bytes(18)),
                                    SimpleNamespace(size=(3, 2), rgb=bytes(18)),
                                    SimpleNamespace(size=(3, 2), rgb=bytes(18))]
        source = capture.ScreenSource(target, 60, grabber)
        self.assertEqual(source.sample(0.02)[2], (2, 3))
        source.next_ns = 0
        self.assertEqual(source.sample(0.02)[2], (3, 2))
        source.next_ns = 0
        self.assertIsNone(source.sample(0.02))

    def test_attestation_rejects_a_mismatch_and_returns_only_the_matching_read(self):
        rect = (0, 0, 2, 3)
        bounds = (rect, rect)
        target, grabber, render = Mock(), Mock(), Mock()
        target.check.return_value = bounds, rect
        pixels = b"abc" * 6
        different = b"def" * 6
        grabber.grab.side_effect = [SimpleNamespace(size=(2, 3), rgb=different),
                                    SimpleNamespace(size=(2, 3), rgb=pixels)]
        render.return_value = pixels
        source = capture.ScreenSource(target, 60, grabber, render=render)
        self.assertIsNone(source.sample(0.02))
        source.next_ns = 0
        self.assertEqual(source.sample(0.02)[2:], ((2, 3), "RGB", pixels))
        target.check.assert_called_with(screen=True, attest=True)

    def test_attestation_requires_initial_wgc_reference_before_accepting_a_frame(self):
        rect = (0, 0, 2, 3)
        target, grabber, render = Mock(), Mock(), Mock()
        target.check.return_value = (rect, rect), rect
        expected, blank = b"abc" * 6, bytes(18)
        grabber.grab.side_effect = [SimpleNamespace(size=(2, 3), rgb=pixels) for pixels in (blank, expected, blank)]
        render.side_effect = [blank, expected, blank]
        source = capture.ScreenSource(target, 60, grabber, render=render, initial=((2, 3), expected))
        self.assertIsNone(source.sample(0.02))
        source.next_ns = 0
        self.assertEqual(source.sample(0.02)[-1], expected)
        source.next_ns = 0
        self.assertEqual(source.sample(0.02)[-1], blank)

    def test_overlap_exceptions_verify_affinity_and_never_use_style_alone_for_mss(self):
        for affinity, layered, excluded, attested in ((0, False, False, False), (1, True, False, False),
                                                       (None, True, False, False), (0, True, False, True),
                                                       (0x11, False, True, True)):
            with self.subTest(affinity=affinity, layered=layered):
                self.assertEqual(capture.attestable_overlap(affinity, layered), attested)

    def test_wgc_close_cannot_be_reported_as_a_clean_stop(self):
        target, capture_class = Mock(), Mock()
        capture_class.return_value.start_free_threaded.return_value = SimpleNamespace(is_finished=lambda: True)
        source = capture.WgcSource(target, capture_class)
        with self.assertRaisesRegex(capture.CaptureError, "closed unexpectedly"):
            with source:
                source.finished.set()

    def test_wgc_frame_with_future_compositor_timestamp_is_archived_as_diagnostic(self):
        target, capture_class = Mock(), Mock()
        target.check.return_value = (((0, 0, 2, 3),), (0, 0, 2, 3))
        control = capture_class.return_value.start_free_threaded.return_value
        control.is_finished.return_value = False
        callback_ns = 5_963_127_796_207_100
        with patch.object(capture.time, "perf_counter_ns", side_effect=[callback_ns - 1_000_000, callback_ns + 50_000]):
            with capture.WgcSource(target, capture_class) as source:
                frame = SimpleNamespace(width=2, height=3, timespan=59_631_277_999_999, frame_buffer=Mock())
                frame.frame_buffer.__getitem__ = Mock(return_value=SimpleNamespace(tobytes=lambda: bytes(18)))
                handler = capture_class.return_value.event.call_args_list[0].args[0]
                handler(frame, control)
                sample = source.sample(0.01)
        self.assertEqual(sample[:3], (callback_ns - 1_000_000, callback_ns + 50_000, (2, 3)))


class ArchiveTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name) / "new-attempt"
        self.archive = capture.Archive(self.directory, "qa-01", "keep-start", "keep", "Exact title", max_bytes=1024, max_gap_ns=100)
        self.click = {"lowerNs": 125, "upperNs": 135, "utcBeforeNs": 1_000_000, "utcAfterNs": 1_000_010}

    def add(self, lower, upper, pixels=b"unchanged"):
        return self.archive.append(lower, upper, pixels, lambda: png(pixels))

    def test_closed_manifest_uses_relative_png_references_and_contiguous_sequences(self):
        self.add(100, 110)
        self.add(140, 150)
        self.add(170, 180, b"changed")
        self.add(190, 200, b"changed")
        self.archive.finish(self.click)
        manifest = json.loads((self.directory / "capture.json").read_text())
        self.assertEqual(set(manifest), {"schemaVersion", "runId", "attemptId", "mode", "vmTitle", "clock", "click", "frames", "closed"})
        self.assertEqual(manifest["click"], self.click)
        self.assertEqual(manifest["schemaVersion"], 1)
        self.assertEqual(manifest["clock"], "host-perf-counter-ns")
        self.assertTrue(manifest["closed"])
        self.assertEqual([frame["seq"] for frame in manifest["frames"]], [0, 1, 2, 3])
        original, duplicate, changed, following = manifest["frames"]
        self.assertEqual(original["file"], duplicate["file"])
        self.assertNotEqual(original["file"], changed["file"])
        self.assertEqual(changed["file"], following["file"])
        for frame in manifest["frames"]:
            self.assertFalse(Path(frame["file"]).is_absolute())
            self.assertEqual(hashlib.sha256((self.directory / frame["file"]).read_bytes()).hexdigest(), frame["sha256"])

    def test_rejects_timestamp_regression_gap_and_corrupted_png(self):
        self.add(100, 110)
        for bounds in ((90, 105), (250, 260), (130, 120), (130, 250)):
            with self.subTest(bounds=bounds), self.assertRaises(capture.CaptureError):
                self.add(*bounds)
        self.add(140, 150)
        self.add(170, 180, b"changed")
        self.add(190, 200, b"changed")
        frame_file = next((self.directory / "frames").glob("*.png"))
        frame_file.write_bytes(b"broken")
        with self.assertRaises(capture.CaptureError):
            self.archive.finish(self.click)
        self.archive.finish(self.click, complete=False)
        self.assertFalse(json.loads((self.directory / "capture.json").read_text())["closed"])

    def test_fast_successive_screen_reads_do_not_have_a_minimum_frame_time(self):
        self.add(100, 110)
        self.add(110, 111, b"new")
        self.add(111, 111)
        self.assertEqual([row["lowerNs"] for row in self.archive.frames], [100, 110, 111])

    def test_same_pixel_bytes_at_a_new_resolution_use_a_new_png(self):
        payload = b"abcd"
        self.archive.append(100, 110, payload, lambda: png(payload), (4, 1))
        self.archive.append(120, 130, payload, lambda: png(payload[::-1]), (2, 2))
        self.assertNotEqual(self.archive.frames[0]["file"], self.archive.frames[1]["file"])

    def test_diagnostic_archive_allows_overlapping_bounds_and_silence_but_never_closes(self):
        archive = capture.Archive(self.directory.parent / "diagnostic", "qa-01", "keep-01", "keep", "Exact title",
                                  max_bytes=1024, max_gap_ns=100, diagnostic=True)
        for upper in (110, 120, 1000, 2000):
            archive.append(100, upper, b"one", lambda: png(b"one"))
        with self.assertRaisesRegex(capture.CaptureError, "diagnostic"):
            archive.finish(self.click)
        archive.finish(None, complete=False)
        self.assertFalse(archive.manifest["closed"])
        self.assertEqual([row["upperNs"] for row in archive.frames], [110, 120, 1000, 2000])

    def test_short_capture_and_disk_budget_fail_closed(self):
        with self.assertRaises(capture.CaptureError):
            self.archive.append(
                100, 110, b"oversize", lambda: capture.PNG_HEADER + b"x" * 2048 + capture.PNG_END)
        self.assertEqual(list((self.directory / "frames").iterdir()), [])
        self.add(100, 110)
        with self.assertRaises(capture.CaptureError):
            self.archive.finish(self.click)
        self.archive.finish(None, complete=False)
        manifest = json.loads((self.directory / "capture.json").read_text())
        self.assertFalse(manifest["closed"])
        self.assertIsNone(manifest["click"])
        self.assertEqual(len(manifest["frames"]), 1)

    def test_record_takes_frames_on_both_sides_of_acknowledged_pointer(self):
        class Source:
            def __enter__(self):
                return self

            def __exit__(self, *error):
                pass

            def sample(self, wait_seconds):
                time.sleep(min(wait_seconds, 0.01))
                lower = time.perf_counter_ns()
                return lower, time.perf_counter_ns(), (1, 1), "RGB", b"abc"

        self.archive.max_gap_ns = 200 * capture.MS
        args = SimpleNamespace(duration=0.15, preroll=0.02, click_timeout=0.02, click_argv=["verified-pointer.exe"])
        state = {"click": None}
        with patch.object(capture.subprocess, "run") as run, patch.object(capture, "encode_png", return_value=png(b"abc")):
            capture.record(args, self.archive, None, Source(), Mock(), state)
        run.assert_called_once()
        self.archive.finish(state["click"])
        self.assertTrue(self.archive.manifest["closed"])


if __name__ == "__main__":
    unittest.main()
