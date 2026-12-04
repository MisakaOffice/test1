#include "handoff.h"

#include <storport.h>

#define LD_QUEUE_DEPTH 32u
#define LD_START_ATTEMPTS 60u
#define LD_START_RETRY_100NS (-5 * 1000 * 1000LL)

typedef struct {
    LIST_ENTRY link;
    PSCSI_REQUEST_BLOCK srb;
} ld_request;

typedef struct {
    KSPIN_LOCK lock;
    KEVENT wake;
    LIST_ENTRY queue;
    ULONG count;
    HANDLE worker;
    PUCHAR buffer;
    PSCSI_REQUEST_BLOCK active;
    BOOLEAN online;
    BOOLEAN removing;
    volatile LONG stopped;
    ld_scsi_disk disk;
    ld_media media;
} ld_adapter;

typedef struct {
    UCHAR function;
    UCHAR cdb_length;
    UCHAR cdb[16];
    ULONG length;
    ld_data_direction direction;
    BOOLEAN mapped;
} ld_command;

static PDRIVER_OBJECT layer_driver;
static BOOTDISK_INFORMATION_EX boot_disk;
static volatile LONG boot_identity_ready;

static VIRTUAL_HW_FIND_ADAPTER ld_find_adapter;
static HW_INITIALIZE ld_initialize;
static HW_PASSIVE_INITIALIZE_ROUTINE ld_passive_initialize;
static HW_STARTIO ld_start_io;
static HW_RESET_BUS ld_reset_bus;
static HW_ADAPTER_CONTROL ld_adapter_control;
static HW_FREE_ADAPTER_RESOURCES ld_free_adapter;
static KSTART_ROUTINE ld_worker;
static DRIVER_REINITIALIZE ld_boot_reinitialize;
DRIVER_INITIALIZE DriverEntry;

static BOOLEAN stopped(ld_adapter *adapter)
{
    return InterlockedCompareExchange(&adapter->stopped, 0, 0) != 0;
}

static void capture_boot_identity(void)
{
    BOOTDISK_INFORMATION_EX information = {0};
    static const GUID nil = {0};
    NTSTATUS status = IoGetBootDiskInformation((PBOOTDISK_INFORMATION)&information, sizeof(information));
    if (NT_SUCCESS(status) &&
        (information.BootDeviceIsGpt || information.SystemDeviceIsGpt || information.BootDeviceSignature != 0 ||
         information.SystemDeviceSignature != 0 || information.BootPartitionOffset != 0 || information.SystemPartitionOffset != 0) &&
        (!information.BootDeviceIsGpt || !IsEqualGUID(&information.BootDeviceGuid, &nil)) &&
        (!information.SystemDeviceIsGpt || !IsEqualGUID(&information.SystemDeviceGuid, &nil))) {
        boot_disk = information;
        InterlockedExchange(&boot_identity_ready, 1);
    }
}

static VOID ld_boot_reinitialize(PDRIVER_OBJECT driver, PVOID context, ULONG count)
{
    UNREFERENCED_PARAMETER(driver);
    UNREFERENCED_PARAMETER(context);
    UNREFERENCED_PARAMETER(count);
    capture_boot_identity();
}

static VOID complete_srb(ld_adapter *adapter, PSCSI_REQUEST_BLOCK srb, UCHAR status, ULONG bytes)
{
    srb->DataTransferLength = bytes;
    srb->SrbStatus = status;
    if (srb->Function == SRB_FUNCTION_EXECUTE_SCSI) {
        srb->ScsiStatus = status & SRB_STATUS_AUTOSENSE_VALID ? 2 : 0;
    }
    StorPortNotification(RequestComplete, adapter, srb);
}

static void finish_command(ld_adapter *adapter, PSCSI_REQUEST_BLOCK srb, ld_scsi_result result)
{
    switch (result.status) {
    case LD_GOOD:
        complete_srb(adapter, srb, SRB_STATUS_SUCCESS, (ULONG)result.transferred);
        return;
    case LD_OVERRUN:
        complete_srb(adapter, srb, SRB_STATUS_DATA_OVERRUN, 0);
        return;
    default:
        if (srb->Function == SRB_FUNCTION_EXECUTE_SCSI) {
            UCHAR status = SRB_STATUS_ERROR;
            if ((srb->SrbFlags & SRB_FLAGS_DISABLE_AUTOSENSE) == 0 &&
                srb->SenseInfoBuffer != NULL && srb->SenseInfoBufferLength >= LD_SENSE_SIZE) {
                ld_scsi_encode_sense(result.sense, srb->SenseInfoBuffer);
                adapter->disk.pending_sense = (ld_sense){0};
                status |= SRB_STATUS_AUTOSENSE_VALID;
            }
            srb->ScsiStatus = 2;
            srb->DataTransferLength = 0;
            srb->SrbStatus = status;
            StorPortNotification(RequestComplete, adapter, srb);
        } else {
            complete_srb(adapter, srb, SRB_STATUS_ERROR, 0);
        }
    }
}

static void cancel_io(ld_adapter *adapter, UCHAR status, BOOLEAN removing)
{
    LIST_ENTRY canceled;
    KIRQL irql;
    InitializeListHead(&canceled);
    KeAcquireSpinLock(&adapter->lock, &irql);
    if (removing) {
        adapter->online = FALSE;
        adapter->removing = TRUE;
    }
    while (!IsListEmpty(&adapter->queue)) {
        PLIST_ENTRY entry = RemoveHeadList(&adapter->queue);
        InsertTailList(&canceled, entry);
    }
    adapter->count = 0;
    PSCSI_REQUEST_BLOCK active = adapter->active;
    adapter->active = NULL;
    KeReleaseSpinLock(&adapter->lock, irql);
    if (active != NULL) {
        complete_srb(adapter, active, status, 0);
    }
    while (!IsListEmpty(&canceled)) {
        PLIST_ENTRY entry = RemoveHeadList(&canceled);
        ld_request *request = CONTAINING_RECORD(entry, ld_request, link);
        complete_srb(adapter, request->srb, status, 0);
    }
    if (removing) {
        KeSetEvent(&adapter->wake, IO_NO_INCREMENT, FALSE);
    }
}

static ld_data_direction direction_of(ULONG flags)
{
    switch (flags & (SRB_FLAGS_DATA_IN | SRB_FLAGS_DATA_OUT)) {
    case 0: return LD_NO_DATA;
    case SRB_FLAGS_DATA_IN: return LD_DATA_IN;
    case SRB_FLAGS_DATA_OUT: return LD_DATA_OUT;
    default: return LD_BAD_DIRECTION;
    }
}

static UCHAR take_command(ld_adapter *adapter, ld_command *command)
{
    KIRQL irql;
    UCHAR status;
    KeAcquireSpinLock(&adapter->lock, &irql);
    if (adapter->removing) {
        status = SRB_STATUS_NO_DEVICE;
    } else if (IsListEmpty(&adapter->queue)) {
        status = SRB_STATUS_PENDING;
    } else {
        PLIST_ENTRY entry = RemoveHeadList(&adapter->queue);
        ld_request *request = CONTAINING_RECORD(entry, ld_request, link);
        PSCSI_REQUEST_BLOCK srb = request->srb;
        --adapter->count;
        adapter->active = srb;
        command->function = srb->Function;
        command->length = srb->DataTransferLength;
        command->direction = direction_of(srb->SrbFlags);
        command->mapped = srb->DataBuffer != NULL;
        if (srb->Function == SRB_FUNCTION_EXECUTE_SCSI) {
            command->cdb_length = srb->CdbLength;
            RtlCopyMemory(command->cdb, srb->Cdb, sizeof(command->cdb));
            if (command->mapped && command->direction == LD_DATA_OUT && command->length != 0) {
                RtlCopyMemory(adapter->buffer, srb->DataBuffer, command->length);
            }
        }
        status = SRB_STATUS_SUCCESS;
    }
    KeReleaseSpinLock(&adapter->lock, irql);
    return status;
}

static void run_command(ld_adapter *adapter, const ld_command *command)
{
    ld_scsi_result result;
    if (stopped(adapter)) {
        result = (ld_scsi_result){.status = LD_CHECK, .sense = {0x02, 0x04, 0}};
    } else if (command->function == SRB_FUNCTION_EXECUTE_SCSI) {
        result = ld_scsi_execute(&adapter->disk, command->cdb, command->cdb_length, command->direction,
                                 command->mapped ? adapter->buffer : NULL, command->length);
    } else {
        result = ld_scsi_flush(&adapter->disk);
    }

    KIRQL irql;
    KeAcquireSpinLock(&adapter->lock, &irql);
    PSCSI_REQUEST_BLOCK srb = adapter->active;
    adapter->active = NULL;
    if (srb != NULL && result.status == LD_GOOD && result.transferred != 0 && command->direction == LD_DATA_IN) {
        RtlCopyMemory(srb->DataBuffer, adapter->buffer, result.transferred);
    }
    KeReleaseSpinLock(&adapter->lock, irql);
    if (srb != NULL) {
        finish_command(adapter, srb, result);
    } else {
        adapter->disk.pending_sense = (ld_sense){0};
    }
}

static BOOLEAN retry_start(NTSTATUS status)
{
    return status == STATUS_NOT_FOUND || status == STATUS_NO_SUCH_DEVICE || status == STATUS_DEVICE_NOT_READY ||
           status == STATUS_VOLUME_DISMOUNTED || status == STATUS_UNRECOGNIZED_VOLUME;
}

static NTSTATUS prepare_media(ld_adapter *adapter)
{
    GUID esp;
    NTSTATUS status = ld_read_settings(layer_driver, &esp);
    if (!NT_SUCCESS(status)) {
        return status;
    }
    LARGE_INTEGER interval;
    interval.QuadPart = LD_START_RETRY_100NS;
    for (ULONG attempt = 0; attempt < LD_START_ATTEMPTS; ++attempt) {
        KIRQL irql;
        KeAcquireSpinLock(&adapter->lock, &irql);
        BOOLEAN cancel = adapter->removing;
        KeReleaseSpinLock(&adapter->lock, irql);
        if (cancel) {
            return STATUS_DELETE_PENDING;
        }
        status = STATUS_DEVICE_NOT_READY;
        if (!stopped(adapter) && InterlockedCompareExchange(&boot_identity_ready, 0, 0) != 0) {
            status = ld_open_media(&adapter->media, &adapter->disk, &esp, &boot_disk);
        }
        if (!retry_start(status)) {
            return status;
        }
        KeWaitForSingleObject(&adapter->wake, Executive, KernelMode, FALSE, &interval);
    }
    return status;
}

static VOID ld_worker(PVOID context)
{
    ld_adapter *adapter = context;
    KeLeaveCriticalRegion();
    NTSTATUS status = prepare_media(adapter);
    if (NT_SUCCESS(status)) {
        KIRQL irql;
        KeAcquireSpinLock(&adapter->lock, &irql);
        BOOLEAN publish = !adapter->removing;
        adapter->online = publish;
        KeReleaseSpinLock(&adapter->lock, irql);
        if (publish) {
            StorPortNotification(BusChangeDetected, adapter, (ULONG)0);
            for (;;) {
                ld_command command = {0};
                UCHAR next = take_command(adapter, &command);
                if (next == SRB_STATUS_NO_DEVICE) {
                    break;
                }
                if (next == SRB_STATUS_PENDING) {
                    KeWaitForSingleObject(&adapter->wake, Executive, KernelMode, FALSE, NULL);
                } else {
                    run_command(adapter, &command);
                }
            }
        }
    } else if (status != STATUS_DELETE_PENDING) {
        DbgPrintEx(DPFLTR_IHVDRIVER_ID, DPFLTR_ERROR_LEVEL, "CloudOSLayerDisk: media not published (0x%08lx)\n", status);
    }
    ld_close_media(&adapter->media);
    PsTerminateSystemThread(STATUS_SUCCESS);
}

static BOOLEAN ld_passive_initialize(PVOID extension)
{
    ld_adapter *adapter = extension;
    adapter->buffer = ExAllocatePool2(POOL_FLAG_NON_PAGED, LD_MAX_TRANSFER, LD_POOL_TAG);
    if (adapter->buffer == NULL) {
        return FALSE;
    }
    OBJECT_ATTRIBUTES attributes;
    InitializeObjectAttributes(&attributes, NULL, OBJ_KERNEL_HANDLE, NULL, NULL);
    NTSTATUS status = PsCreateSystemThread(&adapter->worker, SYNCHRONIZE, &attributes, NULL, NULL, ld_worker, adapter);
    if (!NT_SUCCESS(status)) {
        ExFreePoolWithTag(adapter->buffer, LD_POOL_TAG);
        adapter->buffer = NULL;
        return FALSE;
    }
    return TRUE;
}

static BOOLEAN ld_initialize(PVOID extension)
{
    ld_adapter *adapter = extension;
    if (adapter->worker != NULL) {
        return TRUE;
    }
    return StorPortEnablePassiveInitialization(extension, ld_passive_initialize);
}

static ULONG ld_find_adapter(PVOID extension, PVOID context, PVOID bus, PVOID lower, PCHAR arguments,
                             PPORT_CONFIGURATION_INFORMATION config, PBOOLEAN again)
{
    UNREFERENCED_PARAMETER(context);
    UNREFERENCED_PARAMETER(bus);
    UNREFERENCED_PARAMETER(lower);
    UNREFERENCED_PARAMETER(arguments);
    *again = FALSE;
    if (config->DumpMode != 0) {
        return SP_RETURN_NOT_FOUND;
    }
    ld_adapter *adapter = extension;
    KeInitializeSpinLock(&adapter->lock);
    KeInitializeEvent(&adapter->wake, SynchronizationEvent, FALSE);
    InitializeListHead(&adapter->queue);
    config->VirtualDevice = TRUE;
    config->NumberOfBuses = 1;
    config->MaximumNumberOfTargets = 1;
    config->MaximumNumberOfLogicalUnits = 1;
    config->InitiatorBusId[0] = 7;
    config->MaximumTransferLength = LD_MAX_TRANSFER;
    config->NumberOfPhysicalBreaks = LD_MAX_TRANSFER / PAGE_SIZE + 1;
    config->MapBuffers = STOR_MAP_ALL_BUFFERS_INCLUDING_READ_WRITE;
    config->NeedPhysicalAddresses = FALSE;
    config->CachesData = FALSE;
    config->AlignmentMask = 0;
    config->ResetTargetSupported = TRUE;
    config->SynchronizationModel = StorSynchronizeFullDuplex;
    config->MaxNumberOfIO = LD_QUEUE_DEPTH;
    config->MaxIOsPerLun = LD_QUEUE_DEPTH;
    config->InitialLunQueueDepth = LD_QUEUE_DEPTH;
    return SP_RETURN_FOUND;
}

static BOOLEAN correct_address(const SCSI_REQUEST_BLOCK *srb)
{
    return srb->PathId == 0 && srb->TargetId == 0 && srb->Lun == 0;
}

static void enqueue(ld_adapter *adapter, PSCSI_REQUEST_BLOCK srb)
{
    if (srb->DataTransferLength > LD_MAX_TRANSFER || srb->SrbExtension == NULL) {
        complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
        return;
    }
    if (srb->Function == SRB_FUNCTION_EXECUTE_SCSI && srb->DataTransferLength != 0 && srb->DataBuffer == NULL) {
        complete_srb(adapter, srb, SRB_STATUS_INSUFFICIENT_RESOURCES, 0);
        return;
    }
    KIRQL irql;
    UCHAR status = SRB_STATUS_PENDING;
    KeAcquireSpinLock(&adapter->lock, &irql);
    if (!adapter->online || adapter->removing || stopped(adapter)) {
        status = SRB_STATUS_NO_DEVICE;
    } else if (adapter->count >= LD_QUEUE_DEPTH) {
        status = SRB_STATUS_BUSY;
    } else {
        ld_request *request = srb->SrbExtension;
        request->srb = srb;
        InsertTailList(&adapter->queue, &request->link);
        ++adapter->count;
    }
    KeReleaseSpinLock(&adapter->lock, irql);
    if (status == SRB_STATUS_PENDING) {
        KeSetEvent(&adapter->wake, IO_NO_INCREMENT, FALSE);
    } else {
        complete_srb(adapter, srb, status, 0);
    }
}

static void pnp_request(ld_adapter *adapter, PSCSI_REQUEST_BLOCK srb)
{
    const SCSI_PNP_REQUEST_BLOCK *pnp = (const SCSI_PNP_REQUEST_BLOCK *)srb;
    const BOOLEAN for_adapter = (pnp->SrbPnPFlags & SRB_PNP_FLAGS_ADAPTER_REQUEST) != 0;
    if (!for_adapter && !correct_address(srb)) {
        complete_srb(adapter, srb, SRB_STATUS_NO_DEVICE, 0);
        return;
    }
    switch (pnp->PnPAction) {
    case StorRemoveDevice:
    case StorSurpriseRemoval:
        if (for_adapter) {
            cancel_io(adapter, SRB_STATUS_NO_DEVICE, TRUE);
        }
        break;
    case StorStopDevice:
        if (for_adapter) {
            InterlockedExchange(&adapter->stopped, 1);
            cancel_io(adapter, SRB_STATUS_NO_DEVICE, FALSE);
        }
        break;
    case StorStartDevice:
        if (for_adapter) {
            InterlockedExchange(&adapter->stopped, 0);
        }
        break;
    case StorQueryCapabilities:
        if (srb->DataBuffer == NULL || srb->DataTransferLength < sizeof(STOR_DEVICE_CAPABILITIES)) {
            complete_srb(adapter, srb, SRB_STATUS_DATA_OVERRUN, 0);
            return;
        }
        RtlZeroMemory(srb->DataBuffer, sizeof(STOR_DEVICE_CAPABILITIES));
        ((PSTOR_DEVICE_CAPABILITIES)srb->DataBuffer)->Version = 1;
        complete_srb(adapter, srb, SRB_STATUS_SUCCESS, sizeof(STOR_DEVICE_CAPABILITIES));
        return;
    case StorQueryResourceRequirements:
    case StorFilterResourceRequirements:
        complete_srb(adapter, srb, SRB_STATUS_SUCCESS, srb->DataTransferLength);
        return;
    default:
        complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
        return;
    }
    complete_srb(adapter, srb, SRB_STATUS_SUCCESS, 0);
}

static BOOLEAN ld_start_io(PVOID extension, PSCSI_REQUEST_BLOCK srb)
{
    ld_adapter *adapter = extension;
    if (srb->Function == SRB_FUNCTION_PNP) {
        pnp_request(adapter, srb);
        return TRUE;
    }
    if (srb->Function == SRB_FUNCTION_POWER) {
        const SCSI_POWER_REQUEST_BLOCK *power = (const SCSI_POWER_REQUEST_BLOCK *)srb;
        if ((power->SrbPowerFlags & SRB_POWER_FLAGS_ADAPTER_REQUEST) == 0 && !correct_address(srb)) {
            complete_srb(adapter, srb, SRB_STATUS_NO_DEVICE, 0);
        } else if (power->PowerAction == StorPowerActionHibernate) {
            complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
        } else if (power->DevicePowerState == StorPowerDeviceD0 || srb->DataTransferLength != 0) {
            complete_srb(adapter, srb, srb->DataTransferLength == 0 ? SRB_STATUS_SUCCESS : SRB_STATUS_INVALID_REQUEST, 0);
        } else {
            enqueue(adapter, srb);
        }
        return TRUE;
    }
    if (!correct_address(srb)) {
        complete_srb(adapter, srb, SRB_STATUS_NO_DEVICE, 0);
        return TRUE;
    }
    switch (srb->Function) {
    case SRB_FUNCTION_EXECUTE_SCSI:
        if (srb->CdbLength > sizeof(srb->Cdb)) {
            complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
            break;
        }
        enqueue(adapter, srb);
        break;
    case SRB_FUNCTION_FLUSH:
    case SRB_FUNCTION_SHUTDOWN:
        if (srb->DataTransferLength != 0) {
            complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
        } else {
            enqueue(adapter, srb);
        }
        break;
    case SRB_FUNCTION_RESET_BUS:
    case SRB_FUNCTION_RESET_DEVICE:
    case SRB_FUNCTION_RESET_LOGICAL_UNIT:
        cancel_io(adapter, SRB_STATUS_BUS_RESET, FALSE);
        complete_srb(adapter, srb, SRB_STATUS_SUCCESS, 0);
        break;
    case SRB_FUNCTION_ABORT_COMMAND:
        complete_srb(adapter, srb, SRB_STATUS_ABORT_FAILED, 0);
        break;
    default:
        complete_srb(adapter, srb, SRB_STATUS_INVALID_REQUEST, 0);
        break;
    }
    return TRUE;
}

static BOOLEAN ld_reset_bus(PVOID extension, ULONG path)
{
    if (path != 0) {
        return FALSE;
    }
    cancel_io(extension, SRB_STATUS_BUS_RESET, FALSE);
    return TRUE;
}

static SCSI_ADAPTER_CONTROL_STATUS ld_adapter_control(PVOID extension, SCSI_ADAPTER_CONTROL_TYPE type, PVOID parameters)
{
    ld_adapter *adapter = extension;
    switch (type) {
    case ScsiQuerySupportedControlTypes: {
        PSCSI_SUPPORTED_CONTROL_TYPE_LIST types = parameters;
        if (types->MaxControlType > ScsiStopAdapter) {
            types->SupportedTypeList[ScsiStopAdapter] = TRUE;
        }
        if (types->MaxControlType > ScsiRestartAdapter) {
            types->SupportedTypeList[ScsiRestartAdapter] = TRUE;
        }
        return ScsiAdapterControlSuccess;
    }
    case ScsiStopAdapter:
        InterlockedExchange(&adapter->stopped, 1);
        return ScsiAdapterControlSuccess;
    case ScsiRestartAdapter:
        InterlockedExchange(&adapter->stopped, 0);
        return ScsiAdapterControlSuccess;
    default:
        return ScsiAdapterControlUnsuccessful;
    }
}

static VOID ld_free_adapter(PVOID extension)
{
    ld_adapter *adapter = extension;
    cancel_io(adapter, SRB_STATUS_NO_DEVICE, TRUE);
    if (adapter->worker != NULL) {
        ZwWaitForSingleObject(adapter->worker, FALSE, NULL);
        ZwClose(adapter->worker);
        adapter->worker = NULL;
    }
    if (adapter->buffer != NULL) {
        ExFreePoolWithTag(adapter->buffer, LD_POOL_TAG);
        adapter->buffer = NULL;
    }
}

NTSTATUS DriverEntry(PDRIVER_OBJECT driver, PUNICODE_STRING path)
{
    layer_driver = driver;
    capture_boot_identity();
    HW_INITIALIZATION_DATA init = {0};
    init.HwInitializationDataSize = sizeof(init);
    init.AdapterInterfaceType = Internal;
    init.HwInitialize = ld_initialize;
    init.HwFindAdapter = (PVOID)ld_find_adapter;
    init.HwStartIo = ld_start_io;
    init.HwResetBus = ld_reset_bus;
    init.HwAdapterControl = ld_adapter_control;
    init.HwFreeAdapterResources = ld_free_adapter;
    init.DeviceExtensionSize = sizeof(ld_adapter);
    init.SrbExtensionSize = sizeof(ld_request);
    init.MapBuffers = STOR_MAP_ALL_BUFFERS_INCLUDING_READ_WRITE;
    init.AutoRequestSense = TRUE;
    init.TaggedQueuing = TRUE;
    init.MultipleRequestPerLu = TRUE;
    init.FeatureSupport = STOR_FEATURE_VIRTUAL_MINIPORT | STOR_FEATURE_ADAPTER_NOT_REQUIRE_IO_PORT;
    init.SrbTypeFlags = SRB_TYPE_FLAG_SCSI_REQUEST_BLOCK;
    init.AddressTypeFlags = ADDRESS_TYPE_FLAG_BTL8;
    NTSTATUS status = (NTSTATUS)StorPortInitialize(driver, path, &init, NULL);
    if (NT_SUCCESS(status) && InterlockedCompareExchange(&boot_identity_ready, 0, 0) == 0) {
        IoRegisterBootDriverReinitialization(driver, ld_boot_reinitialize, NULL);
    }
    return status;
}
