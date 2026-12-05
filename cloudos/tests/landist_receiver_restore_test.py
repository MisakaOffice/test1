import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import landist_receiver_restore as restore


def evidence():
    def source(revision, nonce, release, parent):
        return {"scope": "native-source-publish-only", "nonce": nonce, "revision": revision,
                "nativeGuest": f"LANDIST_WINDOWS:{nonce}:r{revision}:nativeVhd=True:marker=True:explorer=42" +
                (f":inherited={'2' * 24}" if revision == 3 else ""),
                "offline": {"draft": False, "readOnlyNoReplay": True, "releaseId": release, "priorReleaseId": parent,
                            "baseSha256": "a" * 64, "publishedSHA256": str(revision + 2) * 64, "publishedBytes": 8192,
                            "marker": f"CloudOS LAN final RC QA r{revision} {nonce}",
                            **({"inheritedMarker": f"CloudOS LAN final RC QA r2 {'2' * 24}"} if revision == 3 else {})}}

    return [source(2, "2" * 24, "b" * 64, "d" * 64), source(3, "3" * 24, "c" * 64, "b" * 64),
            {"action": "baseline-status", "systemId": "win10-ltsc", "version": "V1", "draft": False,
             "verification": "authenticated-catalog", "publishedRevision": 3, "publishedReleaseId": "c" * 64},
            {"systemId": "win10-ltsc", "revision": 3, "bootable": True, "releaseId": "c" * 64,
             "v0Digest": "a" * 64, "v1Digest": "5" * 64, "manifestSha256": "e" * 64}]


def plan(data=None):
    records = evidence() if data is None else data
    return restore.make_plan([json.dumps(item).encode() for item in records], "1" * 32,
                             "8599e78f-37ec-4282-ac24-a7aca4119fd7", "none", "first", None)


class RestorePlanTest(unittest.TestCase):
    def test_requires_exact_release_predecessor_commit_and_markers(self):
        self.assertEqual(plan()["r3Release"], "c" * 64)
        for index, key, new in ((0, "nonce", "9" * 24), (2, "draft", True), (2, "publishedRevision", 2),
                                (3, "v1Digest", "9" * 64), (3, "bootable", False)):
            records = evidence()
            records[index][key] = new
            with self.subTest(index=index, key=key), self.assertRaises(ValueError):
                plan(records)
        records = evidence()
        records[1]["offline"]["priorReleaseId"] = "f" * 64
        with self.assertRaises(ValueError):
            plan(records)

    def test_second_media_requires_one_matching_first_record(self):
        first = plan()
        record = (f'LANDIST_RECEIVER_RESTORE:{first["run"]}:first:{first["evidence"]}:{first["uuid"]}:'
                  f'{first["r3Release"]}:133000000000000000:1234abcd:{"f" * 32}:none')
        args = ([json.dumps(item).encode() for item in evidence()], first["run"], first["uuid"], "none", "restored")
        second = restore.make_plan(*args, record)
        self.assertEqual(second["token"], "f" * 32)
        self.assertEqual(second["boot"], "133000000000000000")
        for bad in (None, record + "\n" + record, record.replace(":first:", ":restored:"), record.replace(first["evidence"], "d" * 64)):
            with self.subTest(first_record=bad), self.assertRaises(ValueError):
                restore.make_plan(*args, bad)
        restored = record.replace(":first:", ":restored:").replace(":133000000000000000:", ":133000000000000001:")
        self.assertEqual(restore.verify_pair(second, restored)["scope"], "paired-windows-probe-records-only")
        for bad in (restored.replace(":133000000000000001:", ":133000000000000000:"),
                    restored.replace(":1234abcd:", ":5678abcd:"), restored.replace(":" + "f" * 32 + ":", ":" + "e" * 32 + ":")):
            with self.subTest(restored_record=bad), self.assertRaises(ValueError):
                restore.verify_pair(second, bad)

    def test_rejects_duplicate_json_even_if_values_agree(self):
        records = [json.dumps(item).encode() for item in evidence()]
        records[3] = b'{"bootable":true,' + records[3][1:]
        with self.assertRaisesRegex(ValueError, "duplicate JSON field"):
            restore.make_plan(records, "1" * 32, "8599e78f-37ec-4282-ac24-a7aca4119fd7", "none", "first", None)

    def test_rejects_nonlocal_or_unpinned_personal_sentinel(self):
        for value in ("C:,abcd1234," + hashlib.sha256(b"sentinel").hexdigest(), "D:,abcd1234", "//remote,D:,abcd1234"):
            with self.subTest(personal=value), self.assertRaises(ValueError):
                restore.make_plan([json.dumps(item).encode() for item in evidence()], "1" * 32,
                                  "8599e78f-37ec-4282-ac24-a7aca4119fd7", value, "first", None)
        raw = [json.dumps(item).encode() for item in evidence()]
        binding = (raw, "1" * 32, "8599e78f-37ec-4282-ac24-a7aca4119fd7")
        first = restore.make_plan(*binding, "D:,abcd1234," + "a" * 64, "first", None)
        other = restore.make_plan(*binding, "D:,abcd1234," + "b" * 64, "first", None)
        self.assertNotEqual(first["evidence"], other["evidence"])

    @unittest.skipUnless(os.name == "nt", "Windows Framework and File Attributes required")
    def test_compiled_probe_refuses_host_and_fixture_checks_file_without_deleting(self):
        compiler = Path(os.environ["SystemRoot"]) / "Microsoft.NET/Framework64/v4.0.30319/csc.exe"
        self.assertTrue(compiler.is_file())
        with tempfile.TemporaryDirectory(prefix="landist-receiver-restore-test-") as temp:
            folder = Path(temp).resolve()
            restore.prepare(folder / "media", plan())
            probe = folder / "media/landist_receiver_restore.exe"
            rejection = subprocess.run([probe], capture_output=True, timeout=10, check=False)
            self.assertEqual(rejection.returncode, 1, (rejection.stdout, rejection.stderr))
            self.assertIn(b"not running from the LANDIST_RESTORE QA optical media", rejection.stderr)
            fixture = folder / "fixture.cs"
            fixture.write_text(r'''
using System;
using System.IO;
using System.Reflection;
internal static class Fixture {
    private static void Main(string[] args) {
        Type probe = Assembly.LoadFile(args[0]).GetType("LandistReceiverRestore", true);
        const BindingFlags PrivateStatic = BindingFlags.NonPublic | BindingFlags.Static;
        MethodInfo absent = probe.GetMethod("RequireAbsent", PrivateStatic);
        MethodInfo loader = probe.GetMethod("IsInstalledLoader", PrivateStatic);
        string normal = "device      vhd=[locate]\\CloudOS\\Boot\\active.vhdx\r\nosdevice    vhd=[locate]\\CloudOS\\Boot\\active.vhdx\r\n";
        if (!(bool)loader.Invoke(null, new object[]{normal})) throw new Exception("production loader was refused");
        string[] invalid = {normal.Replace("[locate]", @"[\\unc\share]"), normal.Replace("active.vhdx", "wrong.vhdx"),
            normal.Split('\n')[0], normal.Replace("device      vhd=[locate]", "device      vhd=[C:]")};
        foreach (string text in invalid)
            if ((bool)loader.Invoke(null, new object[]{text})) throw new Exception("unsafe loader accepted");
        string path = Path.Combine(args[1], "scratch.tmp");
        absent.Invoke(null, new object[]{path});
        File.WriteAllText(path, "fixture");
        try { absent.Invoke(null, new object[]{path}); throw new Exception("existing scratch file accepted"); }
        catch (TargetInvocationException error) { if (!error.InnerException.Message.Contains("file remains")) throw; }
        if (File.ReadAllText(path) != "fixture") throw new Exception("absence check mutated scratch");
        Console.WriteLine("fixture-only");
    }
}
''', encoding="ascii")
            exe = fixture.with_suffix(".exe")
            subprocess.run([compiler, "/nologo", "/warnaserror", "/platform:x64", f"/out:{exe}", fixture], timeout=20, check=True)
            result = subprocess.run([exe, probe, folder], capture_output=True, timeout=10, check=False)
            self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
            self.assertIn(b"fixture-only", result.stdout)


if __name__ == "__main__":
    unittest.main()
