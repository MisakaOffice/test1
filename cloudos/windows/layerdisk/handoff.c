#include "handoff.h"

#include <aux_klib.h>

#include "../../firmware/handoffnode/record.h"
#include "../../firmware/uefi/layerboot.h"

#define LD_MAX_QCOW2_FILE (UINT64_C(1) << 56)
#define LD_MAX_ACPI_IDS 16384u
#define LD_ACPI_PROVIDER 0x41435049u
#define LD_CLHB_TABLE 0x42484c43u

_Static_assert(sizeof(GUID) == 16, "CLHB GUID layout");

NTSTATUS ld_read_settings(PDRIVER_OBJECT driver, GUID *esp)
{
    HANDLE key;
    NTSTATUS status = IoOpenDriverRegistryKey(driver, DriverRegKeyParameters, KEY_QUERY_VALUE, 0, &key);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    UNICODE_STRING value;
    RtlInitUnicodeString(&value, L"HandoffPartition");
    union {
        KEY_VALUE_PARTIAL_INFORMATION info;
        UCHAR bytes[FIELD_OFFSET(KEY_VALUE_PARTIAL_INFORMATION, Data) + 37 * sizeof(WCHAR)];
    } data;
    ULONG returned;
    status = ZwQueryValueKey(key, &value, KeyValuePartialInformation, &data, sizeof(data), &returned);
    ZwClose(key);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    const WCHAR *input = (const WCHAR *)data.info.Data;
    if (returned != sizeof(data.bytes) || data.info.Type != REG_SZ ||
        data.info.DataLength != 37 * sizeof(WCHAR) || input[36] != L'\0') {
        return STATUS_INVALID_PARAMETER;
    }
    WCHAR literal[39];
    literal[0] = L'{';
    for (size_t index = 0; index < 36; ++index) {
        WCHAR byte = input[index];
        if (index == 8 || index == 13 || index == 18 || index == 23) {
            if (byte != L'-') {
                return STATUS_INVALID_PARAMETER;
            }
        } else if (!((byte >= L'0' && byte <= L'9') || (byte >= L'a' && byte <= L'f'))) {
            return STATUS_INVALID_PARAMETER;
        }
        literal[index + 1] = byte;
    }
    literal[37] = L'}';
    literal[38] = L'\0';
    UNICODE_STRING guid;
    RtlInitUnicodeString(&guid, literal);
    static const GUID nil = {0};
    status = RtlGUIDFromString(&guid, esp);
    return NT_SUCCESS(status) && IsEqualGUID(esp, &nil) ? STATUS_INVALID_PARAMETER : status;
}

static int fetch_file(void *context, uint64_t offset, void *out, size_t length)
{
    ld_image_file *file = context;
    if (offset > file->size || length > file->size - offset || length > MAXULONG) {
        return -1;
    }
    LARGE_INTEGER position;
    position.QuadPart = (LONGLONG)offset;
    IO_STATUS_BLOCK io;
    NTSTATUS status = ZwReadFile(file->handle, NULL, NULL, NULL, &io, out, (ULONG)length, &position, NULL);
    return status == STATUS_SUCCESS && io.Information == length ? 0 : -1;
}

static int write_leaf(void *context, uint64_t offset, const void *data, size_t length)
{
    ld_image_file *file = context;
    if (offset > file->size || length > file->size - offset || length > MAXULONG) {
        return -1;
    }
    LARGE_INTEGER position;
    position.QuadPart = (LONGLONG)offset;
    IO_STATUS_BLOCK io;
    NTSTATUS status = ZwWriteFile(file->handle, NULL, NULL, NULL, &io, (PVOID)data, (ULONG)length, &position, NULL);
    return status == STATUS_SUCCESS && io.Information == length ? 0 : -1;
}

static int extend_leaf(void *context, uint64_t length)
{
    ld_image_file *file = context;
    if (length < file->size || length > LD_MAX_QCOW2_FILE) {
        return -1;
    }
    FILE_END_OF_FILE_INFORMATION end;
    end.EndOfFile.QuadPart = (LONGLONG)length;
    IO_STATUS_BLOCK io;
    if (!NT_SUCCESS(ZwSetInformationFile(file->handle, &io, &end, sizeof(end), FileEndOfFileInformation))) {
        return -1;
    }
    file->size = length;
    return 0;
}

static int flush_leaf(void *context)
{
    ld_image_file *file = context;
    IO_STATUS_BLOCK io;
    return ZwFlushBuffersFile(file->handle, &io) == STATUS_SUCCESS ? 0 : -1;
}

static NTSTATUS file_info(ld_image_file *file, BOOLEAN single_link)
{
    IO_STATUS_BLOCK io;
    FILE_STANDARD_INFORMATION info;
    NTSTATUS status = ZwQueryInformationFile(file->handle, &io, &info, sizeof(info), FileStandardInformation);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    if (info.EndOfFile.QuadPart <= 0 || info.Directory || info.DeletePending || (single_link && info.NumberOfLinks != 1)) {
        return STATUS_INVALID_PARAMETER;
    }
    file->size = (ULONGLONG)info.EndOfFile.QuadPart;
    if (single_link) {
        FILE_INTERNAL_INFORMATION identity;
        status = ZwQueryInformationFile(file->handle, &io, &identity, sizeof(identity), FileInternalInformation);
        if (NT_SUCCESS(status)) {
            file->id = (ULONGLONG)identity.IndexNumber.QuadPart;
            if (file->id == 0) {
                return STATUS_INVALID_PARAMETER;
            }
        }
    }
    return status;
}

static NTSTATUS read_config(const GUID *esp, const BOOTDISK_INFORMATION_EX *boot, layer_config *config)
{
    HANDLE root = NULL;
    HANDLE efi = NULL;
    HANDLE cloudos = NULL;
    ld_image_file file = {0};
    ULONGLONG capacity;
    NTSTATUS status = ld_open_volume(esp, boot, TRUE, &root, &capacity);
    if (NT_SUCCESS(status)) {
        status = ld_open_component(root, "EFI", sizeof("EFI") - 1, TRUE, FALSE, &efi);
    }
    if (NT_SUCCESS(status)) {
        status = ld_open_component(efi, "CloudOS", sizeof("CloudOS") - 1, TRUE, FALSE, &cloudos);
    }
    if (NT_SUCCESS(status)) {
        status = ld_open_component(cloudos, "layerboot.cfg", sizeof("layerboot.cfg") - 1, FALSE, FALSE, &file.handle);
    }
    if (NT_SUCCESS(status)) {
        status = file_info(&file, FALSE);
    }
    if (NT_SUCCESS(status)) {
        char bytes[LAYER_CONFIG_MAX];
        if (file.size > sizeof(bytes) || fetch_file(&file, 0, bytes, (size_t)file.size) != 0 ||
            !layer_parse_config(bytes, (size_t)file.size, config)) {
            status = STATUS_INVALID_PARAMETER;
        }
    }
    if (file.handle != NULL) ZwClose(file.handle);
    if (cloudos != NULL) ZwClose(cloudos);
    if (efi != NULL) ZwClose(efi);
    if (root != NULL) ZwClose(root);
    return status;
}

static NTSTATUS verify_firmware(const GUID *esp, const layer_config *config)
{
    ULONG bytes = 0;
    NTSTATUS status = AuxKlibInitialize();
    if (!NT_SUCCESS(status)) {
        return status;
    }
    status = AuxKlibEnumerateSystemFirmwareTables(LD_ACPI_PROVIDER, NULL, 0, &bytes);
    if (!NT_SUCCESS(status) && status != STATUS_BUFFER_TOO_SMALL) {
        return status;
    }
    if (bytes == 0 || bytes % sizeof(ULONG) != 0 || bytes > LD_MAX_ACPI_IDS * sizeof(ULONG)) {
        return STATUS_DEVICE_CONFIGURATION_ERROR;
    }
    ULONG *ids = ExAllocatePool2(POOL_FLAG_NON_PAGED, bytes, LD_POOL_TAG);
    if (ids == NULL) {
        return STATUS_INSUFFICIENT_RESOURCES;
    }
    ULONG returned = 0;
    status = AuxKlibEnumerateSystemFirmwareTables(LD_ACPI_PROVIDER, ids, bytes, &returned);
    ULONG matches = 0;
    if (NT_SUCCESS(status) && returned <= bytes && returned % sizeof(ULONG) == 0) {
        for (ULONG index = 0; index < returned / sizeof(ULONG); ++index) {
            if (ids[index] == LD_CLHB_TABLE) {
                ++matches;
            }
        }
    }
    ExFreePoolWithTag(ids, LD_POOL_TAG);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    if (matches != 1) {
        return STATUS_DEVICE_CONFIGURATION_ERROR;
    }
    UCHAR table[CLOUD_HANDOFF_SIZE];
    status = AuxKlibGetSystemFirmwareTable(LD_ACPI_PROVIDER, LD_CLHB_TABLE, table, sizeof(table), &returned);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    return cloud_handoff_matches(table, returned, esp, config->volume, config->dir, config->image) ?
           STATUS_SUCCESS : STATUS_DEVICE_CONFIGURATION_ERROR;
}

static NTSTATUS open_chain_ld(ld_media *media, HANDLE directory, const char *image, cq_disk *layers, ULONGLONG capacity)
{
    layer_chain names = {0};
    const char *name = image;
    for (size_t index = 0; index < CQ_MAX_CHAIN_DEPTH; ++index) {
        if (!layer_chain_push(&names, name)) {
            return STATUS_FILE_CORRUPT_ERROR;
        }
        ld_image_file *file = &media->files[index];
        NTSTATUS status = ld_open_component(directory, name, strlen(name), FALSE, index == 0, &file->handle);
        if (NT_SUCCESS(status)) {
            status = file_info(file, TRUE);
        }
        if (!NT_SUCCESS(status)) {
            return status;
        }
        for (size_t previous = 0; previous < index; ++previous) {
            if (media->files[previous].id == file->id) {
                return STATUS_FILE_CORRUPT_ERROR;
            }
        }
        cq_disk *layer = &layers[index];
        if (file->size > capacity || cq_open(layer, fetch_file, file, file->size) != 0 ||
            layer->virtual_size == 0 || layer->virtual_size % LD_BLOCK_SIZE != 0 ||
            layer->virtual_size != layers[0].virtual_size) {
            return STATUS_FILE_CORRUPT_ERROR;
        }
        if (index != 0) {
            layers[index - 1].parent = layer;
        }
        if (layer->backing_name[0] == '\0') {
            return STATUS_SUCCESS;
        }
        name = layer->backing_name;
    }
    return STATUS_FILE_CORRUPT_ERROR;
}

static NTSTATUS open_data(ld_media *media, ld_scsi_disk *disk, const layer_config *config, const BOOTDISK_INFORMATION_EX *boot)
{
    GUID partition;
    RtlCopyMemory(&partition, config->volume, sizeof(partition));
    HANDLE directories[1 + LAYER_NAME_MAX / 2];
    size_t count = 0;
    ULONGLONG capacity;
    NTSTATUS status = ld_open_volume(&partition, boot, FALSE, &directories[0], &capacity);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    ++count;
    const char *component = config->dir + 1;
    for (const char *cursor = component; ; ++cursor) {
        if (*cursor != '\\' && *cursor != '\0') {
            continue;
        }
        if (count == RTL_NUMBER_OF(directories)) {
            status = STATUS_OBJECT_NAME_INVALID;
            break;
        }
        status = ld_open_component(directories[count - 1], component, (size_t)(cursor - component), TRUE, FALSE,
                                   &directories[count]);
        if (!NT_SUCCESS(status)) {
            break;
        }
        ++count;
        if (*cursor == '\0') {
            break;
        }
        component = cursor + 1;
    }
    if (NT_SUCCESS(status)) {
        status = open_chain_ld(media, directories[count - 1], config->image, media->layers, capacity);
        if (NT_SUCCESS(status)) {
            size_t workspace_size = cq_rw_workspace_size(media->layers[0].file_size);
            if (workspace_size == 0) {
                status = STATUS_FILE_CORRUPT_ERROR;
            } else {
                media->workspace = ExAllocatePool2(POOL_FLAG_NON_PAGED, workspace_size, LD_POOL_TAG);
                if (media->workspace == NULL) {
                    status = STATUS_INSUFFICIENT_RESOURCES;
                } else {
                    cq_rw_io io = {write_leaf, extend_leaf, flush_leaf, min(capacity, LD_MAX_QCOW2_FILE)};
                    int result = ld_attach_qcow2(disk, &media->writer, &media->layers[0], &io, media->workspace,
                                                workspace_size, config->volume, media->files[0].id);
                    if (result != CQ_RW_OK) {
                        status = result == CQ_RW_IO ? STATUS_IO_DEVICE_ERROR : STATUS_FILE_CORRUPT_ERROR;
                    }
                }
            }
        }
    }
    while (count != 0) {
        ZwClose(directories[--count]);
    }
    return status;
}

NTSTATUS ld_open_media(ld_media *media, ld_scsi_disk *disk, const GUID *esp, const BOOTDISK_INFORMATION_EX *boot)
{
    layer_config config;
    NTSTATUS status = read_config(esp, boot, &config);
    if (NT_SUCCESS(status)) {
        status = verify_firmware(esp, &config);
    }
    if (NT_SUCCESS(status)) {
        status = open_data(media, disk, &config, boot);
    }
    if (!NT_SUCCESS(status)) {
        ld_close_media(media);
    }
    return status;
}

void ld_close_media(ld_media *media)
{
    for (size_t index = CQ_MAX_CHAIN_DEPTH; index != 0; --index) {
        HANDLE handle = media->files[index - 1].handle;
        if (handle != NULL) {
            ZwClose(handle);
            media->files[index - 1].handle = NULL;
        }
    }
    if (media->workspace != NULL) {
        ExFreePoolWithTag(media->workspace, LD_POOL_TAG);
        media->workspace = NULL;
    }
}
