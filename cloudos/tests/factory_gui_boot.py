import re
import struct
import uuid


GLOBAL_EFI = uuid.UUID("8be4df61-93ca-11d2-aa0d-00e098032b8c").bytes_le
WINDOWS_LOADER = r"\EFI\Microsoft\Boot\bootmgfw.efi"
CLOUDOS_LOADERS = {r"\efi\cloudos\shimx64.efi", r"\efi\cloudos\grubx64.efi", r"\efi\debian\shimx64.efi", r"\efi\debian\grubx64.efi"}
MAX_NVRAM_BYTES = 2 << 20


def need(condition, message):
    if not condition:
        raise ValueError(message)


def efi_boot_variables(raw):
    need(raw.startswith(b"MRVN\x01\x00\x00\x00"), "Unsupported VMware NVRAM container")
    offset, store = 8, None
    while offset < len(raw):
        need(offset + 12 <= len(raw), "Truncated VMware NVRAM section")
        name, size = struct.unpack_from("<8sI", raw, offset)
        offset += 12
        need(offset + size <= len(raw), "VMware NVRAM section exceeds file")
        if name == b"EFI_NV\x00\x00":
            need(store is None, "Multiple VMware EFI variable stores")
            store = raw[offset:offset + size]
        offset += size
    need(store is not None and len(store) >= 16 and store.startswith(b"VMWNVRAM"), "Unsupported VMware EFI variable store")
    end = 16 + struct.unpack_from("<I", store, 12)[0]
    need(end <= len(store), "Truncated VMware EFI variable store")
    offset, entries = 16, {}
    while offset < end:
        if store[offset] == 0xff and not store[offset:end].rstrip(b"\xff"):
            break
        need(offset + 28 <= end, "Truncated VMware EFI variable header")
        vendor, attributes, size, name_size = struct.unpack_from("<16sIII", store, offset)
        offset += 28
        need(2 <= name_size <= size and name_size % 2 == 0 and offset + size <= end, "Invalid VMware EFI variable bounds")
        if vendor == GLOBAL_EFI:
            text = store[offset:offset + name_size].decode("utf-16-le")
            need(text.endswith("\0") and "\0" not in text[:-1], "Invalid EFI variable name")
            name = text[:-1]
            match = re.fullmatch(r"Boot([0-9a-fA-F]{4})", name)
            if match or name in ("BootOrder", "BootNext"):
                key = "Boot" + match[1].upper() if match else name
                need(attributes == 7 and key not in entries, f"Invalid or duplicate VMware {key} variable")
                entries[key] = store[offset + name_size:offset + size]
        offset += size
    return entries


def efi_string(data):
    for offset in range(0, len(data) - 1, 2):
        if data[offset:offset + 2] == b"\0\0":
            return data[:offset].decode("utf-16-le"), data[offset + 2:]
    return "", b""


def esp_option(value, esp):
    if len(value) < 8:
        return None
    flags, path_size = struct.unpack_from("<IH", value)
    if not flags & 1 or flags & ~0x0b:
        return None
    description, remaining = efi_string(value[6:])
    if not description or not 50 <= path_size <= len(remaining):
        return None
    path = remaining[:path_size]
    expected_hd = struct.pack("<BBHIQQ16sBB", 4, 1, 42, esp["number"], esp["first_lba"], esp["size_bytes"] // 512,
                              uuid.UUID(esp["id"]).bytes_le, 2, 2)
    while len(path) >= 4 and path[0] in (1, 2, 3):
        size = struct.unpack_from("<H", path, 2)[0]
        if not 4 <= size <= len(path):
            return None
        path = path[size:]
    if not path.startswith(expected_hd):
        return None
    path = path[len(expected_hd):]
    if len(path) < 8 or path[:2] != b"\x04\x04":
        return None
    size = struct.unpack_from("<H", path, 2)[0]
    if size < 6 or path[size:] != b"\x7f\xff\x04\x00":
        return None
    loader, extra = efi_string(path[4:size])
    return (description, loader) if loader and not extra else None


def firmware_windows(raw, esp):
    variables = efi_boot_variables(raw)
    options = {name[4:]: option for name, data in variables.items()
               if name not in ("BootNext", "BootOrder") and (option := esp_option(data, esp))}
    matches = [(number, description) for number, (description, loader) in options.items() if loader.casefold() == WINDOWS_LOADER.casefold()]
    need(len(matches) == 1, "No unique active Windows EFI option for the bound ESP in offline NVRAM")
    number, description = matches[0]
    order = variables.get("BootOrder")
    if order is not None:
        need(len(order) >= 2 and len(order) % 2 == 0, "Invalid offline BootOrder length")
        order = [f"{entry[0]:04X}" for entry in struct.iter_unpack("<H", order)]
        need(len(order) == len(set(order)), "Duplicate entries in offline BootOrder")
    next_boot = variables.get("BootNext")
    if next_boot is not None:
        need(len(next_boot) == 2, "Invalid offline BootNext length")
        next_boot = f"{struct.unpack('<H', next_boot)[0]:04X}"
    default_boot = order[0] if order else None
    default_option = options.get(default_boot)
    if default_boot == number:
        target = "windows"
    elif default_option and default_option[1].casefold() in CLOUDOS_LOADERS:
        target = "cloudos"
    else:
        target = "unknown"
    return {"windowsBoot": number, "description": description, "espPartUuid": esp["id"], "loader": WINDOWS_LOADER,
            "bootOrder": order, "bootNext": next_boot, "defaultBoot": default_boot, "defaultTarget": target,
            "defaultDescription": default_option[0] if default_option else None,
            "defaultLoader": default_option[1] if default_option else None}
