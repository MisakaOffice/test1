#ifndef CLOUDOS_EFI_H
#define CLOUDOS_EFI_H

#include <stddef.h>
#include <stdint.h>

#define EFIAPI __attribute__((ms_abi))

typedef void *efi_handle;
typedef uint64_t efi_status;
typedef uint64_t efi_physical_address;
typedef uint8_t efi_boolean;

#define EFI_ERROR(code) (UINT64_C(0x8000000000000000) | (code))
#define EFI_SUCCESS UINT64_C(0)
#define EFI_LOAD_ERROR EFI_ERROR(1)
#define EFI_INVALID_PARAMETER EFI_ERROR(2)
#define EFI_UNSUPPORTED EFI_ERROR(3)
#define EFI_BAD_BUFFER_SIZE EFI_ERROR(4)
#define EFI_DEVICE_ERROR EFI_ERROR(7)
#define EFI_WRITE_PROTECTED EFI_ERROR(8)
#define EFI_OUT_OF_RESOURCES EFI_ERROR(9)
#define EFI_VOLUME_CORRUPTED EFI_ERROR(10)
#define EFI_NO_MEDIA EFI_ERROR(12)
#define EFI_MEDIA_CHANGED EFI_ERROR(13)
#define EFI_NOT_FOUND EFI_ERROR(14)
#define EFI_ACCESS_DENIED EFI_ERROR(15)
#define EFI_ALREADY_STARTED EFI_ERROR(20)
#define EFI_COMPROMISED_DATA EFI_ERROR(33)

#define EFI_FILE_MODE_READ UINT64_C(1)
#define EFI_FILE_DIRECTORY UINT64_C(0x10)
#define EFI_PAGE_SIZE 4096u

typedef struct {
    uint32_t first;
    uint16_t second;
    uint16_t third;
    uint8_t tail[8];
} efi_guid;

typedef struct {
    uint64_t signature;
    uint32_t revision;
    uint32_t header_size;
    uint32_t crc;
    uint32_t reserved;
} efi_table_header;

typedef struct efi_system_table efi_system_table;
typedef struct efi_text_output efi_text_output;
typedef struct efi_file efi_file;
typedef struct efi_simple_fs efi_simple_fs;
typedef struct efi_block_io efi_block_io;
typedef void (EFIAPI *efi_unused_fn)(void);
typedef efi_status (EFIAPI *efi_unload_image)(efi_handle);

typedef enum {
    EFI_ALLOCATE_ANY_PAGES,
    EFI_ALLOCATE_MAX_ADDRESS,
    EFI_ALLOCATE_ADDRESS
} efi_allocate_type;

typedef enum {
    EFI_RESERVED_MEMORY_TYPE,
    EFI_LOADER_CODE,
    EFI_LOADER_DATA,
    EFI_BOOT_SERVICES_CODE,
    EFI_BOOT_SERVICES_DATA
} efi_memory_type;

typedef enum {
    EFI_ALL_HANDLES,
    EFI_BY_REGISTER_NOTIFY,
    EFI_BY_PROTOCOL
} efi_locate_search_type;

typedef struct {
    efi_table_header header;
    efi_unused_fn raise_tpl;
    efi_unused_fn restore_tpl;
    efi_status (EFIAPI *allocate_pages)(efi_allocate_type, efi_memory_type, size_t, efi_physical_address *);
    efi_status (EFIAPI *free_pages)(efi_physical_address, size_t);
    efi_unused_fn get_memory_map;
    efi_status (EFIAPI *allocate_pool)(efi_memory_type, size_t, void **);
    efi_status (EFIAPI *free_pool)(void *);
    efi_unused_fn create_event;
    efi_unused_fn set_timer;
    efi_unused_fn wait_for_event;
    efi_unused_fn signal_event;
    efi_unused_fn close_event;
    efi_unused_fn check_event;
    efi_unused_fn install_protocol_interface;
    efi_unused_fn reinstall_protocol_interface;
    efi_unused_fn uninstall_protocol_interface;
    efi_status (EFIAPI *handle_protocol)(efi_handle, const efi_guid *, void **);
    void *reserved;
    efi_unused_fn register_protocol_notify;
    efi_unused_fn locate_handle;
    efi_status (EFIAPI *locate_device_path)(const efi_guid *, const uint8_t **, efi_handle *);
    efi_unused_fn install_configuration_table;
    efi_status (EFIAPI *load_image)(efi_boolean, efi_handle, const uint8_t *, const void *, size_t, efi_handle *);
    efi_status (EFIAPI *start_image)(efi_handle, size_t *, uint16_t **);
    efi_unused_fn exit;
    efi_unload_image unload_image;
    efi_unused_fn exit_boot_services;
    efi_unused_fn get_next_monotonic_count;
    efi_unused_fn stall;
    efi_unused_fn set_watchdog_timer;
    efi_status (EFIAPI *connect_controller)(efi_handle, efi_handle *, const uint8_t *, efi_boolean);
    efi_status (EFIAPI *disconnect_controller)(efi_handle, efi_handle, efi_handle);
    efi_unused_fn open_protocol;
    efi_unused_fn close_protocol;
    efi_unused_fn open_protocol_information;
    efi_unused_fn protocols_per_handle;
    efi_status (EFIAPI *locate_handle_buffer)(efi_locate_search_type, const efi_guid *, void *, size_t *, efi_handle **);
    efi_status (EFIAPI *locate_protocol)(const efi_guid *, void *, void **);
    efi_status (EFIAPI *install_multiple_protocol_interfaces)(efi_handle *, ...);
    efi_status (EFIAPI *uninstall_multiple_protocol_interfaces)(efi_handle, ...);
} efi_boot_services;

struct efi_text_output {
    efi_unused_fn reset;
    efi_status (EFIAPI *output_string)(efi_text_output *, const uint16_t *);
};

struct efi_system_table {
    efi_table_header header;
    uint16_t *firmware_vendor;
    uint32_t firmware_revision;
    efi_handle console_in_handle;
    void *console_in;
    efi_handle console_out_handle;
    efi_text_output *console_out;
    efi_handle standard_error_handle;
    efi_text_output *standard_error;
    void *runtime_services;
    efi_boot_services *boot_services;
};

typedef struct {
    uint32_t revision;
    efi_handle parent_handle;
    efi_system_table *system_table;
    efi_handle device_handle;
    uint8_t *file_path;
    void *reserved;
    uint32_t load_options_size;
    void *load_options;
    void *image_base;
    uint64_t image_size;
    efi_memory_type image_code_type;
    efi_memory_type image_data_type;
    efi_unload_image unload;
} efi_loaded_image;

struct efi_file {
    uint64_t revision;
    efi_status (EFIAPI *open)(efi_file *, efi_file **, const uint16_t *, uint64_t, uint64_t);
    efi_status (EFIAPI *close)(efi_file *);
    efi_unused_fn delete_file;
    efi_status (EFIAPI *read)(efi_file *, size_t *, void *);
    efi_unused_fn write;
    efi_unused_fn get_position;
    efi_status (EFIAPI *set_position)(efi_file *, uint64_t);
    efi_status (EFIAPI *get_info)(efi_file *, const efi_guid *, size_t *, void *);
};

struct efi_simple_fs {
    uint64_t revision;
    efi_status (EFIAPI *open_volume)(efi_simple_fs *, efi_file **);
};

typedef struct {
    uint64_t size;
    uint64_t file_size;
    uint64_t physical_size;
    uint8_t timestamps[48];
    uint64_t attribute;
    uint16_t name[256];
} efi_file_info;

typedef struct {
    uint32_t media_id;
    efi_boolean removable_media;
    efi_boolean media_present;
    efi_boolean logical_partition;
    efi_boolean read_only;
    efi_boolean write_caching;
    uint32_t block_size;
    uint32_t io_align;
    uint64_t last_block;
    uint64_t lowest_aligned_lba;
    uint32_t logical_blocks_per_physical_block;
    uint32_t optimal_transfer_length_granularity;
} efi_block_io_media;

struct efi_block_io {
    uint64_t revision;
    efi_block_io_media *media;
    efi_status (EFIAPI *reset)(efi_block_io *, efi_boolean);
    efi_status (EFIAPI *read_blocks)(efi_block_io *, uint32_t, uint64_t, size_t, void *);
    efi_status (EFIAPI *write_blocks)(efi_block_io *, uint32_t, uint64_t, size_t, void *);
    efi_status (EFIAPI *flush_blocks)(efi_block_io *);
};

typedef struct efi_disk_io efi_disk_io;
struct efi_disk_io {
    uint64_t revision;
    efi_status (EFIAPI *read_disk)(efi_disk_io *, uint32_t, uint64_t, size_t, void *);
};

typedef struct {
    uint32_t revision;
    uint32_t type;
    efi_boolean system;
    uint8_t reserved[7];
    efi_guid type_guid;
    efi_guid unique_guid;
} efi_partition_info_gpt;

extern const efi_guid efi_loaded_image_guid;
extern const efi_guid efi_device_path_guid;
extern const efi_guid efi_simple_fs_guid;
extern const efi_guid efi_file_info_guid;
extern const efi_guid efi_block_io_guid;
extern const efi_guid efi_disk_io_guid;
extern const efi_guid efi_partition_info_guid;

_Static_assert(sizeof(void *) == 8 && sizeof(efi_guid) == 16, "x64 UEFI ABI required");
_Static_assert(offsetof(efi_system_table, boot_services) == 96, "EFI_SYSTEM_TABLE layout");
_Static_assert(offsetof(efi_boot_services, handle_protocol) == 152, "EFI_BOOT_SERVICES layout");
_Static_assert(offsetof(efi_boot_services, load_image) == 200, "EFI_BOOT_SERVICES image layout");
_Static_assert(offsetof(efi_boot_services, connect_controller) == 264, "EFI_BOOT_SERVICES controller layout");
_Static_assert(offsetof(efi_boot_services, locate_handle_buffer) == 312, "EFI_BOOT_SERVICES handle buffer layout");
_Static_assert(offsetof(efi_boot_services, uninstall_multiple_protocol_interfaces) == 336, "EFI_BOOT_SERVICES protocol layout");
_Static_assert(offsetof(efi_loaded_image, unload) == 88, "EFI_LOADED_IMAGE_PROTOCOL layout");
_Static_assert(offsetof(efi_file_info, name) == 80, "EFI_FILE_INFO layout");
_Static_assert(offsetof(efi_block_io_media, last_block) == 24, "EFI_BLOCK_IO_MEDIA layout");
_Static_assert(offsetof(efi_file, get_info) == 64, "EFI_FILE_PROTOCOL layout");
_Static_assert(offsetof(efi_partition_info_gpt, type_guid) == 16 &&
    offsetof(efi_partition_info_gpt, unique_guid) == 32, "EFI_PARTITION_INFO_PROTOCOL layout");

#endif
