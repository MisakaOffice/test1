"""Read-only boot-stage diagnostics for the stopped, guarded Windows update draft."""

import argparse
import datetime as dt
import json
import os
import re
import struct
import subprocess
import time
import uuid
import xml.etree.ElementTree as ET
from contextlib import ExitStack
from pathlib import Path
from unittest.mock import patch

from landist_rc_vmware import PARENT, PHOTOS, QEMU, guarded_parent
from landist_rc_migrate import CHILD
from landist_reuse_readonly import points, reader, vmdk
from landist_windows_smoke import inventory, require
from Evtx.Evtx import FileHeader
from dissect.hypervisor.disk import vhdx


NS = "{http://schemas.microsoft.com/win/2004/08/events/event}"
WINBOOT = "CloudOS\\Boot\\"
LOGDIR = "Windows\\System32\\winevt\\Logs\\"
EVENT_LOGS = ("System.evtx", "Microsoft-Windows-Winlogon%4Operational.evtx",
              "Microsoft-Windows-BitLocker-API%4Management.evtx", "Microsoft-Windows-Kernel-Boot%4Operational.evtx")


def evidence(vmx, utc):
    require(os.path.normcase(vmx) not in inventory(), "Draft VM is not stopped")
    disk_path = vmx.with_name("rc1-child.vmdk")
    require(disk_path.resolve() == disk_path and not disk_path.with_suffix(".vmdk.lck").exists(), "Draft disk is redirected or locked")
    require(not list(CHILD.glob("*.vmss")), "Draft is suspended")
    result = {"classification": "read-only-forensics-no-replay", "sinceUTC": utc, "events": {}, "layerHeaders": {}}
    deadline = time.monotonic() + 45
    with guarded_parent(), ExitStack() as stack:
        probe = subprocess.run([QEMU, "info", "--output=json", "--backing-chain", disk_path], timeout=15, check=True, capture_output=True)
        chain = json.loads(probe.stdout)
        require([Path(item["filename"]) for item in chain] == [disk_path, PARENT], "Unexpected draft backing chain")
        parent = stack.enter_context(PARENT.open("rb"))
        with patch.object(reader, "DISK", disk_path):
            child = stack.enter_context(reader.protected_image(disk_path))
        base_disk = vmdk.VMDK(reader.ReadView(parent, str(PARENT)))

        def local_parent(path, hint):
            require(Path(hint) == PARENT, "Draft VMDK points outside pinned source")
            return base_disk

        with patch.object(vmdk, "open_parent", local_parent):
            disk = vmdk.VMDK(reader.ReadView(child, str(disk_path)))
        outer = reader.gpt(disk, disk.size, 512, mirror=True)["partitions"]
        cache = reader.partition_ntfs(disk, next(part for part in outer if part["number"] == 4))
        require(cache.volume_name == "WINCACHE", "Wrong outer filesystem")
        opened = {}
        for filename in ("base.vhdx", "version-1.vhdx", "active.vhdx"):
            record = reader.guest_record(cache, WINBOOT + filename)
            require(record is not None, f"Missing {filename}")
            source = stack.enter_context(record.open())
            recent_headers = [reader.read_at(source, offset, 4096) for offset in (64 << 10, 128 << 10)]
            latest = max(recent_headers, key=lambda data: struct.unpack_from("<Q", data, 8)[0])
            pending = any(latest[48:64])
            info = {"bytes": record.size(), "lastWriteUTC": record.attributes.STANDARD_INFORMATION.last_modification_time.isoformat(),
                    "pendingVhdxLog": pending}
            result["layerHeaders"][filename] = info
            if pending:
                require(filename == "active.vhdx", "Unexpected unclean published layer")
                result["limitation"] = "Active VHDX log requires replay; no read of inner filesystem attempted"
                return result
            points.vhdx_metadata(source, record.size())
            source.seek(0)

            def only_inner_parent(path, locator):
                name = locator["relative_path"].replace(".\\", "", 1).lower()
                require(name in opened, "VHDX does not refer to an already opened sibling")
                ancestor = opened[name]
                require(uuid.UUID(locator["parent_linkage"]) == uuid.UUID(bytes_le=ancestor.header.data_write_guid), "Wrong parent GUID")
                return ancestor

            with patch.object(vhdx, "open_parent", only_inner_parent):
                opened[filename] = vhdx.VHDX(reader.ReadView(source, filename))

        active = opened["active.vhdx"]
        parts = reader.gpt(active, active.size, active.sector_size, mirror=True)["partitions"]
        windows_part = next(part for part in parts if part["number"] == 2)
        signature = reader.read_at(active, windows_part["offset_bytes"] + 3, 8)
        result["innerPartitionSignature"] = signature.decode("ascii", "replace")
        if signature != b"NTFS    ":
            return result
        windows = reader.partition_ntfs(active, windows_part)
        require(windows.volume_name == "Windows", "Unexpected Windows filesystem")
        for log in EVENT_LOGS:
            require(time.monotonic() < deadline, "Forensics deadline exceeded")
            node = reader.guest_record(windows, LOGDIR + log)
            if node is None:
                continue
            require(node.size() <= 32 << 20, "Oversized EVTX file")
            with node.open() as stream:
                raw = stream.read((32 << 20) + 1)
            events = []
            for record in FileHeader(raw, 0).records():
                require(time.monotonic() < deadline, "EVTX decode deadline exceeded")
                if record.timestamp() < dt.datetime.fromisoformat(utc):
                    continue
                try:
                    event = ET.fromstring(record.xml()).find(NS + "System")
                    events.append({"id": event.findtext(NS + "EventID"), "provider": event.find(NS + "Provider").get("Name"),
                                   "utc": event.find(NS + "TimeCreated").get("SystemTime")})
                except (ET.ParseError, ValueError, AttributeError):
                    continue
            result["events"][log] = events[-20:]
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inspect-stopped-draft", action="store_true", required=True)
    parser.parse_args()
    try:
        audit = evidence(CHILD / "rc1.vmx", "2026-12-04T21:18:47+00:00")
        output = PHOTOS / "landist-rc-final-draft-offline-audit.json"
        with output.open("x", encoding="utf-8") as stream:
            stream.write(json.dumps(audit, indent=2) + "\n")
        print(json.dumps(audit, indent=2))
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")
