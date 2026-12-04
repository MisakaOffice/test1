#include "volumes.h"

#include <initguid.h>
#include <ntdddisk.h>
#include <ntddvol.h>

static NTSTATUS query_device(HANDLE device, ULONG code, void *out, ULONG size, ULONG_PTR *returned)
{
    IO_STATUS_BLOCK io;
    NTSTATUS status = ZwDeviceIoControlFile(device, NULL, NULL, NULL, &io, code, NULL, 0, out, size);
    if (NT_SUCCESS(status)) {
        *returned = io.Information;
    }
    return status;
}

static NTSTATUS query_storage(HANDLE disk, void *out, ULONG size, ULONG_PTR *returned)
{
    STORAGE_PROPERTY_QUERY query = {0};
    query.PropertyId = StorageDeviceProperty;
    query.QueryType = PropertyStandardQuery;
    IO_STATUS_BLOCK io;
    NTSTATUS status = ZwDeviceIoControlFile(disk, NULL, NULL, NULL, &io, IOCTL_STORAGE_QUERY_PROPERTY,
                                            &query, sizeof(query), out, size);
    if (NT_SUCCESS(status)) {
        *returned = io.Information;
    }
    return status;
}

static NTSTATUS check_storage_bus(HANDLE disk)
{
    STORAGE_DESCRIPTOR_HEADER header;
    ULONG_PTR returned;
    NTSTATUS status = query_storage(disk, &header, sizeof(header), &returned);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    if (returned < sizeof(header) || header.Size < sizeof(STORAGE_DEVICE_DESCRIPTOR) || header.Size > 65536) {
        return STATUS_INVALID_DEVICE_STATE;
    }
    STORAGE_DEVICE_DESCRIPTOR *descriptor = ExAllocatePool2(POOL_FLAG_NON_PAGED, header.Size, LD_POOL_TAG);
    if (descriptor == NULL) {
        return STATUS_INSUFFICIENT_RESOURCES;
    }
    status = query_storage(disk, descriptor, header.Size, &returned);
    if (NT_SUCCESS(status)) {
        if (returned < sizeof(*descriptor)) {
            status = STATUS_INVALID_DEVICE_STATE;
        } else {
            switch (descriptor->BusType) {
            case BusTypeScsi: case BusTypeAta: case BusTypeUsb: case BusTypeRAID:
            case BusTypeSas: case BusTypeSata: case BusTypeNvme: case BusTypeUfs:
                break;
            default:
                status = STATUS_ACCESS_DENIED;
                break;
            }
        }
    }
    ExFreePoolWithTag(descriptor, LD_POOL_TAG);
    return status;
}

static NTSTATUS open_device(PUNICODE_STRING path, ULONG options, HANDLE *handle)
{
    OBJECT_ATTRIBUTES attributes;
    IO_STATUS_BLOCK io;
    InitializeObjectAttributes(&attributes, path, OBJ_KERNEL_HANDLE | OBJ_CASE_INSENSITIVE, NULL, NULL);
    ACCESS_MASK access = FILE_READ_ATTRIBUTES | SYNCHRONIZE;
    if ((options & FILE_DIRECTORY_FILE) != 0) {
        access |= FILE_TRAVERSE;
    }
    return ZwOpenFile(handle, access, &attributes, &io,
                      FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, FILE_SYNCHRONOUS_IO_NONALERT | options);
}

static NTSTATUS open_interface(PCWSTR link, HANDLE *handle)
{
    UNICODE_STRING path;
    RtlInitUnicodeString(&path, link);
    return open_device(&path, 0, handle);
}

static NTSTATUS reject_reparse(HANDLE handle)
{
    IO_STATUS_BLOCK io;
    FILE_BASIC_INFORMATION basic;
    NTSTATUS status = ZwQueryInformationFile(handle, &io, &basic, sizeof(basic), FileBasicInformation);
    if (NT_SUCCESS(status) && (basic.FileAttributes & FILE_ATTRIBUTE_REPARSE_POINT) != 0) {
        return STATUS_REPARSE_POINT_ENCOUNTERED;
    }
    return status;
}

NTSTATUS ld_open_component(HANDLE directory, const char *name, size_t length,
                          BOOLEAN is_directory, BOOLEAN writable, HANDLE *handle)
{
    WCHAR chars[256];
    if (length == 0 || length >= RTL_NUMBER_OF(chars)) {
        return STATUS_OBJECT_NAME_INVALID;
    }
    for (size_t index = 0; index < length; ++index) {
        char byte = name[index];
        if (!((byte >= 'A' && byte <= 'Z') || (byte >= 'a' && byte <= 'z') ||
              (byte >= '0' && byte <= '9') || byte == '.' || byte == '_' || byte == '-')) {
            return STATUS_OBJECT_NAME_INVALID;
        }
        chars[index] = (WCHAR)byte;
    }
    if (chars[length - 1] == L'.') {
        return STATUS_OBJECT_NAME_INVALID;
    }
    UNICODE_STRING path = {(USHORT)(length * sizeof(WCHAR)), sizeof(chars), chars};
    OBJECT_ATTRIBUTES attributes;
    IO_STATUS_BLOCK io;
    ACCESS_MASK access = FILE_READ_ATTRIBUTES | SYNCHRONIZE;
    access |= is_directory ? FILE_TRAVERSE : FILE_READ_DATA;
    if (writable) {
        access |= FILE_WRITE_DATA;
    }
    InitializeObjectAttributes(&attributes, &path, OBJ_KERNEL_HANDLE | OBJ_CASE_INSENSITIVE | OBJ_DONT_REPARSE,
                               directory, NULL);
    NTSTATUS status = ZwOpenFile(handle, access, &attributes, &io, FILE_SHARE_READ,
                                 FILE_SYNCHRONOUS_IO_NONALERT | FILE_OPEN_REPARSE_POINT |
                                 (is_directory ? FILE_DIRECTORY_FILE : FILE_NON_DIRECTORY_FILE));
    if (!NT_SUCCESS(status)) {
        return status;
    }
    status = reject_reparse(*handle);
    if (!NT_SUCCESS(status)) {
        ZwClose(*handle);
        *handle = NULL;
    }
    return status;
}

static BOOLEAN same_gpt_partition(const PARTITION_INFORMATION_EX *left, const PARTITION_INFORMATION_EX *right)
{
    return left->PartitionStyle == PARTITION_STYLE_GPT && right->PartitionStyle == PARTITION_STYLE_GPT &&
           IsEqualGUID(&left->Gpt.PartitionId, &right->Gpt.PartitionId) &&
           IsEqualGUID(&left->Gpt.PartitionType, &right->Gpt.PartitionType) &&
           left->StartingOffset.QuadPart == right->StartingOffset.QuadPart &&
           left->PartitionLength.QuadPart == right->PartitionLength.QuadPart;
}

static NTSTATUS check_disk_layout(HANDLE disk, const PARTITION_INFORMATION_EX *part, const BOOTDISK_INFORMATION_EX *boot)
{
    const ULONG layout_size = 65536;
    DRIVE_LAYOUT_INFORMATION_EX *layout = ExAllocatePool2(POOL_FLAG_NON_PAGED, layout_size, LD_POOL_TAG);
    if (layout == NULL) {
        return STATUS_INSUFFICIENT_RESOURCES;
    }
    ULONG_PTR returned;
    NTSTATUS status = query_device(disk, IOCTL_DISK_GET_DRIVE_LAYOUT_EX, layout, layout_size, &returned);
    if (NT_SUCCESS(status)) {
        const ULONG header_size = FIELD_OFFSET(DRIVE_LAYOUT_INFORMATION_EX, PartitionEntry);
        static const GUID nil = {0};
        if (returned < header_size || layout->PartitionStyle != PARTITION_STYLE_GPT ||
            layout->PartitionCount > (returned - header_size) / sizeof(layout->PartitionEntry[0])) {
            status = STATUS_INVALID_DEVICE_STATE;
        } else if (IsEqualGUID(&layout->Gpt.DiskId, &nil) ||
                   (boot->BootDeviceIsGpt && IsEqualGUID(&layout->Gpt.DiskId, &boot->BootDeviceGuid)) ||
                   (boot->SystemDeviceIsGpt && IsEqualGUID(&layout->Gpt.DiskId, &boot->SystemDeviceGuid))) {
            status = STATUS_ACCESS_DENIED;
        } else {
            ULONG matches = 0;
            for (ULONG index = 0; index < layout->PartitionCount; ++index) {
                if (same_gpt_partition(part, &layout->PartitionEntry[index])) {
                    ++matches;
                }
            }
            if (matches != 1) {
                status = STATUS_ACCESS_DENIED;
            }
        }
    }
    ExFreePoolWithTag(layout, LD_POOL_TAG);
    return status;
}

static NTSTATUS check_data_disk(HANDLE volume, const PARTITION_INFORMATION_EX *part, const BOOTDISK_INFORMATION_EX *boot)
{
    VOLUME_DISK_EXTENTS extents;
    ULONG_PTR returned;
    NTSTATUS status = query_device(volume, IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS, &extents, sizeof(extents), &returned);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    if (returned < sizeof(extents) || extents.NumberOfDiskExtents != 1 ||
        extents.Extents[0].StartingOffset.QuadPart != part->StartingOffset.QuadPart ||
        extents.Extents[0].ExtentLength.QuadPart != part->PartitionLength.QuadPart) {
        return STATUS_ACCESS_DENIED;
    }
    PWSTR interfaces;
    status = IoGetDeviceInterfaces(&GUID_DEVINTERFACE_DISK, NULL, 0, &interfaces);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    status = STATUS_NOT_FOUND;
    for (PCWSTR link = interfaces; *link != L'\0'; link += wcslen(link) + 1) {
        HANDLE disk;
        if (!NT_SUCCESS(open_interface(link, &disk))) {
            continue;
        }
        STORAGE_DEVICE_NUMBER number;
        BOOLEAN match = NT_SUCCESS(query_device(disk, IOCTL_STORAGE_GET_DEVICE_NUMBER, &number, sizeof(number), &returned)) &&
                        returned >= sizeof(number) && number.DeviceType == FILE_DEVICE_DISK &&
                        number.DeviceNumber == extents.Extents[0].DiskNumber;
        if (match) {
            status = check_storage_bus(disk);
            if (NT_SUCCESS(status)) {
                status = check_disk_layout(disk, part, boot);
            }
        }
        ZwClose(disk);
        if (match) {
            break;
        }
    }
    ExFreePool(interfaces);
    return status;
}

static BOOLEAN fs_name_is(const FILE_FS_ATTRIBUTE_INFORMATION *info, PCWSTR name)
{
    size_t bytes = wcslen(name) * sizeof(WCHAR);
    return info->FileSystemNameLength == bytes && RtlCompareMemory(info->FileSystemName, name, bytes) == bytes;
}

static NTSTATUS check_root(HANDLE volume, HANDLE root, BOOLEAN esp)
{
    PFILE_OBJECT volume_file;
    PFILE_OBJECT root_file;
    NTSTATUS status = ObReferenceObjectByHandle(volume, 0, *IoFileObjectType, KernelMode, (PVOID *)&volume_file, NULL);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    status = ObReferenceObjectByHandle(root, 0, *IoFileObjectType, KernelMode, (PVOID *)&root_file, NULL);
    if (NT_SUCCESS(status)) {
        PDEVICE_OBJECT source = root_file->Vpb != NULL ? root_file->Vpb->RealDevice : NULL;
        PDEVICE_OBJECT volume_device = volume_file->Vpb != NULL ? volume_file->Vpb->RealDevice : volume_file->DeviceObject;
        if (source == NULL || volume_device == NULL) {
            status = STATUS_WRONG_VOLUME;
        } else {
            PDEVICE_OBJECT source_base = IoGetDeviceAttachmentBaseRef(source);
            PDEVICE_OBJECT volume_base = IoGetDeviceAttachmentBaseRef(volume_device);
            if (source_base != volume_base ||
                (!esp && ((source->Flags | source_base->Flags) & DO_SYSTEM_BOOT_PARTITION) != 0)) {
                status = STATUS_WRONG_VOLUME;
            }
            ObDereferenceObject(volume_base);
            ObDereferenceObject(source_base);
        }
        ObDereferenceObject(root_file);
    }
    ObDereferenceObject(volume_file);
    if (!NT_SUCCESS(status)) {
        return status;
    }

    IO_STATUS_BLOCK io;
    union {
        FILE_FS_ATTRIBUTE_INFORMATION info;
        UCHAR bytes[128];
    } fs;
    status = ZwQueryVolumeInformationFile(root, &io, &fs, sizeof(fs), FileFsAttributeInformation);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    if (esp ? !(fs_name_is(&fs.info, L"FAT") || fs_name_is(&fs.info, L"FAT12") ||
                fs_name_is(&fs.info, L"FAT16") || fs_name_is(&fs.info, L"FAT32")) : !fs_name_is(&fs.info, L"NTFS")) {
        return STATUS_WRONG_VOLUME;
    }
    FILE_FS_DEVICE_INFORMATION device;
    status = ZwQueryVolumeInformationFile(root, &io, &device, sizeof(device), FileFsDeviceInformation);
    if (NT_SUCCESS(status) && ((device.Characteristics & FILE_REMOTE_DEVICE) != 0 ||
        (!esp && (device.Characteristics & FILE_READ_ONLY_DEVICE) != 0))) {
        return STATUS_ACCESS_DENIED;
    }
    return NT_SUCCESS(status) ? reject_reparse(root) : status;
}

static NTSTATUS open_root(PCWSTR interface, HANDLE volume, BOOLEAN esp, HANDLE *root)
{
    size_t length = wcslen(interface);
    if (length > (MAXUSHORT / sizeof(WCHAR)) - 2) {
        return STATUS_OBJECT_NAME_INVALID;
    }
    USHORT bytes = (USHORT)((length + 2) * sizeof(WCHAR));
    WCHAR *name = ExAllocatePool2(POOL_FLAG_NON_PAGED, bytes, LD_POOL_TAG);
    if (name == NULL) {
        return STATUS_INSUFFICIENT_RESOURCES;
    }
    RtlCopyMemory(name, interface, length * sizeof(WCHAR));
    name[length] = L'\\';
    name[length + 1] = L'\0';
    UNICODE_STRING path = {bytes - (USHORT)sizeof(WCHAR), bytes, name};
    NTSTATUS status = open_device(&path, FILE_DIRECTORY_FILE, root);
    ExFreePoolWithTag(name, LD_POOL_TAG);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    status = check_root(volume, *root, esp);
    if (!NT_SUCCESS(status)) {
        ZwClose(*root);
        *root = NULL;
    }
    return status;
}

NTSTATUS ld_open_volume(const GUID *partition, const BOOTDISK_INFORMATION_EX *boot,
                       BOOLEAN esp, HANDLE *root, ULONGLONG *capacity)
{
    PWSTR interfaces;
    NTSTATUS status = IoGetDeviceInterfaces(&GUID_DEVINTERFACE_VOLUME, NULL, 0, &interfaces);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    HANDLE selected = NULL;
    PCWSTR selected_link = NULL;
    PARTITION_INFORMATION_EX selected_part;
    status = STATUS_NOT_FOUND;
    for (PCWSTR link = interfaces; *link != L'\0'; link += wcslen(link) + 1) {
        HANDLE volume;
        if (!NT_SUCCESS(open_interface(link, &volume))) {
            continue;
        }
        PARTITION_INFORMATION_EX part;
        ULONG_PTR returned;
        if (!NT_SUCCESS(query_device(volume, IOCTL_DISK_GET_PARTITION_INFO_EX, &part, sizeof(part), &returned)) ||
            returned < sizeof(part) || part.PartitionStyle != PARTITION_STYLE_GPT ||
            !IsEqualGUID(partition, &part.Gpt.PartitionId)) {
            ZwClose(volume);
            continue;
        }
        if (selected != NULL) {
            ZwClose(volume);
            status = STATUS_OBJECT_NAME_COLLISION;
            break;
        }
        selected = volume;
        selected_link = link;
        selected_part = part;
        status = STATUS_SUCCESS;
    }
    if (NT_SUCCESS(status)) {
        if (!IsEqualGUID(&selected_part.Gpt.PartitionType, esp ? &PARTITION_SYSTEM_GUID : &PARTITION_BASIC_DATA_GUID) ||
            selected_part.StartingOffset.QuadPart <= 0 || selected_part.PartitionLength.QuadPart <= 0 ||
            (!esp && (selected_part.Gpt.Attributes & (GPT_BASIC_DATA_ATTRIBUTE_READ_ONLY | GPT_BASIC_DATA_ATTRIBUTE_OFFLINE |
                                                     GPT_BASIC_DATA_ATTRIBUTE_SHADOW_COPY)) != 0)) {
            status = STATUS_WRONG_VOLUME;
        } else if (!esp) {
            status = check_data_disk(selected, &selected_part, boot);
        }
        if (NT_SUCCESS(status)) {
            status = open_root(selected_link, selected, esp, root);
            if (NT_SUCCESS(status)) {
                *capacity = (ULONGLONG)selected_part.PartitionLength.QuadPart;
            }
        }
    }
    if (selected != NULL) {
        ZwClose(selected);
    }
    ExFreePool(interfaces);
    return status;
}
