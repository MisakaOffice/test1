"""Work off-VM: bind trusted publish/commit records and prepare read-only probe media inputs."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import uuid


LABEL = "LANDIST_RESTORE"
MARKER = "LANDIST_RECEIVER_RESTORE:"
HEX64 = r"[a-f0-9]{64}"
MAX_RECORD = 2 << 20
FIELDS = ("phase", "run", "uuid", "evidence", "r2Nonce", "r3Nonce", "r2Release", "r3Release",
          "personal", "boot", "volume", "token")


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def hex_id(value, length):
    return isinstance(value, str) and re.fullmatch(rf"[a-f0-9]{{{length}}}", value) and int(value, 16) != 0


def unique_fields(pairs):
    out = {}
    for key, value in pairs:
        require(key not in out, "duplicate JSON field: " + key)
        out[key] = value
    return out


def read_bounded(path):
    with path.open("rb") as stream:
        data = stream.read(MAX_RECORD + 1)
    require(len(data) <= MAX_RECORD, f"oversized evidence: {path}")
    return data


def source_record(item, revision):
    require(item.get("scope") == "native-source-publish-only" and type(item.get("revision")) is int and
            item["revision"] == revision and hex_id(item.get("nonce"), 24) and isinstance(item.get("offline"), dict),
            f"missing authenticated r{revision} source replay")
    offline, nonce = item["offline"], item["nonce"]
    require(offline.get("draft") is False and offline.get("readOnlyNoReplay") is True and
            all(hex_id(offline.get(key), 64) for key in ("releaseId", "priorReleaseId", "baseSha256", "publishedSHA256")) and
            type(offline.get("publishedBytes")) is int and offline["publishedBytes"] > 0 and
            offline.get("marker") == f"CloudOS LAN final RC QA r{revision} {nonce}", f"r{revision} offline seal or marker is missing")
    return offline, nonce


def parse_record(text, phase, plan):
    require(isinstance(text, str), f"missing {phase} COM1 evidence")
    relevant = [line for line in text.splitlines() if line.startswith(f'{MARKER}{plan["run"]}:')]
    require(len(relevant) == 1, f"missing or duplicate {phase} COM1 evidence; use separate fresh logs")
    prefix = f'{MARKER}{plan["run"]}:{phase}:{plan["evidence"]}:{plan["uuid"]}:{plan["r3Release"]}:'
    match = re.fullmatch(re.escape(prefix) + r"([1-9][0-9]{16,17}):([a-f0-9]{8}):([a-f0-9]{32}):(none|verified)", relevant[0])
    require(match is not None and hex_id(match[2], 8) and hex_id(match[3], 32) and
            match[4] == ("none" if plan["personal"] == "none" else "verified"), f"unbound {phase} COM1 evidence")
    return match[1], match[2], match[3]


def make_plan(records, run, machine, personal, phase, first_log):
    require(hex_id(run, 32), "use a fresh nonzero 32-hex receiver run ID")
    machine_id = uuid.UUID(machine)
    require(str(machine_id) == machine and machine_id.int not in (0, (1 << 128) - 1),
            "require the pre-enrolled receiver SMBIOS UUID in canonical lowercase")
    match = re.fullmatch(r"([D-Z]):,([a-f0-9]{8}),([a-f0-9]{64})", personal)
    require(personal == "none" or match and hex_id(match[2], 8) and hex_id(match[3], 64),
            "personal policy: explicitly none or DRIVE:,NTFS_SERIAL,SENTINEL_SHA256")
    require(len(records) == 4 and all(0 < len(item) <= MAX_RECORD for item in records), "need four bounded evidence records")
    items = [json.loads(item, object_pairs_hook=unique_fields) for item in records]
    require(all(isinstance(item, dict) for item in items), "evidence must be JSON objects")
    source2, nonce2 = source_record(items[0], 2)
    source3, nonce3 = source_record(items[1], 3)
    release2, release3 = source2["releaseId"], source3["releaseId"]
    require(nonce2 != nonce3 and release2 != release3 and source3["priorReleaseId"] == release2 and
            source2["baseSha256"] == source3["baseSha256"] and source3.get("inheritedMarker") == source2["marker"],
            "r3 is not the authenticated successor of the selected r2")
    for item, nonce, revision, suffix in ((items[0], nonce2, 2, ""), (items[1], nonce3, 3, ":inherited=" + nonce2)):
        witness = f"LANDIST_WINDOWS:{nonce}:r{revision}:nativeVhd=True:marker=True:explorer="
        require(isinstance(item.get("nativeGuest"), str) and
                re.fullmatch(re.escape(witness) + r"[1-9][0-9]*" + re.escape(suffix), item["nativeGuest"]),
                f"missing exact source r{revision} native marker witness")
    catalog, receipt = items[2:]
    require(catalog.get("action") == "baseline-status" and catalog.get("systemId") == "win10-ltsc" and
            catalog.get("version") == "V1" and catalog.get("draft") is False and
            catalog.get("verification") == "authenticated-catalog" and type(catalog.get("publishedRevision")) is int and
            catalog["publishedRevision"] == 3 and catalog.get("publishedReleaseId") == release3,
            "receiver authenticated catalog does not report the installed r3")
    require(receipt.get("systemId") == "win10-ltsc" and type(receipt.get("revision")) is int and receipt["revision"] == 3 and
            receipt.get("bootable") is True and receipt.get("releaseId") == release3 and
            receipt.get("v0Digest") == source3["baseSha256"] and receipt.get("v1Digest") == source3["publishedSHA256"] and
            hex_id(receipt.get("manifestSha256"), 64), "receiver commit receipt does not match the sealed r3")
    require(phase in ("first", "restored"), "unknown probe phase")
    binding = f"{run}\0{machine}\0{personal}\0".encode("ascii")
    evidence = hashlib.sha256(b"landist-receiver-restore-v1\0" + binding +
                              b"".join(hashlib.sha256(item).digest() for item in records)).hexdigest()
    plan = dict(phase=phase, run=run, uuid=machine, evidence=evidence, r2Nonce=nonce2, r3Nonce=nonce3,
                r2Release=release2, r3Release=release3, personal=personal, boot="-", volume="-", token="-")
    if phase == "restored":
        plan["boot"], plan["volume"], plan["token"] = parse_record(first_log, "first", plan)
    else:
        require(first_log is None, "first media does not take prior evidence")
    return plan


def verify_pair(plan, restored_log):
    boot, volume, token = parse_record(restored_log, "restored", plan)
    require(int(boot) > int(plan["boot"]) and volume == plan["volume"] and token == plan["token"],
            "restored evidence is not a later boot of the same installed volume and token")
    return {"scope": "paired-windows-probe-records-only", "run": plan["run"], "releaseId": plan["r3Release"],
            "firstBoot": plan["boot"], "restoredBoot": boot, "evidence": plan["evidence"]}


def prepare(output, plan):
    compiler = Path(os.environ["SystemRoot"]) / "Microsoft.NET/Framework64/v4.0.30319/csc.exe"
    require(compiler.is_file() and output.parent.resolve(strict=True) == output.parent.absolute(), "need Windows csc and a local unredirected output parent")
    require(not output.exists(), "output must be a new directory")
    output.mkdir()
    exe = output / "landist_receiver_restore.exe"
    subprocess.run([compiler, "/nologo", "/warnaserror", "/target:exe", "/platform:x64", "/r:System.Management.dll",
                    f"/out:{exe}", Path(__file__).with_suffix(".cs")], timeout=45, check=True)
    with (output / "landist_receiver_restore.plan").open("x", encoding="ascii", newline="\n") as stream:
        stream.write("".join(f"{key}={plan[key]}\n" for key in FIELDS))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("first", "restored", "verify"))
    for key in ("r2", "r3", "catalog", "receipt"):
        parser.add_argument("--" + key, type=Path, required=True)
    parser.add_argument("--run", required=True)
    parser.add_argument("--machine", required=True)
    parser.add_argument("--personal", required=True)
    parser.add_argument("--first-log", type=Path)
    parser.add_argument("--restored-log", type=Path)
    parser.add_argument("--out", type=Path)
    args = parser.parse_args()
    try:
        require((args.phase == "verify") == (args.restored_log is not None) and
                (args.phase != "verify") == (args.out is not None), "use --out to prepare, --restored-log to verify")
        logs = read_bounded(args.first_log).decode("utf-8", errors="replace") if args.first_log else None
        plan = make_plan([read_bounded(path) for path in (args.r2, args.r3, args.catalog, args.receipt)], args.run,
                         args.machine, args.personal, "restored" if args.phase == "verify" else args.phase, logs)
        if args.phase == "verify":
            print(json.dumps(verify_pair(plan, read_bounded(args.restored_log).decode("utf-8", errors="replace"))))
        else:
            prepare(args.out, plan)
            print(json.dumps({"mediaInputs": str(args.out), "isoLabel": LABEL, "phase": args.phase, "releaseId": plan["r3Release"]}))
    except (KeyError, OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"receiver probe refused: {error}\n")


if __name__ == "__main__":
    main()
