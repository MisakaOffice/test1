#include "virtual_disk.h"
#include "../handoffnode/ssdt.h"

#define MAX_BOOT_IMAGE (64u * 1024u * 1024u)
#define WIDE(text) ((const uint16_t *)u##text)

static const char boot_file[] = "\\EFI\\BOOT\\BOOTX64.EFI";
extern const uint8_t embedded_disk_driver[];
extern const size_t embedded_disk_driver_size;
typedef efi_status (EFIAPI *application_entry)(efi_handle, efi_system_table *);
efi_status EFIAPI efi_main(efi_handle image, efi_system_table *system);
static application_entry volatile cloudos_image_entry = efi_main;

static void show(efi_system_table *system, const uint16_t *message, efi_status status)
{
    efi_text_output *console = system->standard_error != NULL ? system->standard_error : system->console_out;
    if (console == NULL) {
        return;
    }
    console->output_string(console, WIDE("CloudOSLayer: "));
    console->output_string(console, message);
    uint16_t hex[24] = {' ', '(', '0', 'x'};
    for (size_t index = 0; index < 16; ++index) {
        hex[4 + index] = (uint16_t)"0123456789abcdef"[(status >> (60 - index * 4)) & 15];
    }
    hex[20] = ')';
    hex[21] = '\r';
    hex[22] = '\n';
    console->output_string(console, hex);
}

static efi_status read_config(efi_boot_services *bs, efi_handle esp, layer_config *config, efi_guid *esp_id)
{
    if (esp == NULL) {
        return EFI_NOT_FOUND;
    }
    size_t esp_size;
    const uint8_t *esp_path = efi_get_path(bs, esp, &esp_size);
    void *interface = NULL;
    static const efi_guid esp_type = {0xc12a7328,0xf81f,0x11d2,{0xba,0x4b,0x00,0xa0,0xc9,0x3e,0xc9,0x3b}};
    if (!efi_logical_partition(bs, esp) || esp_path == NULL ||
        bs->handle_protocol(esp, &efi_partition_info_guid, &interface) != EFI_SUCCESS || !interface) {
        return EFI_UNSUPPORTED;
    }
    const efi_partition_info_gpt *partition = interface;
    if (partition->type != 2 || !layer_equal(&partition->type_guid, &esp_type, sizeof(esp_type)) ||
        !layer_gpt_path_matches(esp_path, esp_size, (const uint8_t *)&partition->unique_guid)) return EFI_ACCESS_DENIED;
    *esp_id = partition->unique_guid;
    efi_file *root = NULL;
    efi_file *file = NULL;
    efi_status status = efi_open_root(bs, esp, &root);
    if (status == EFI_SUCCESS) {
        status = root->open(root, &file, WIDE("\\EFI\\CloudOS\\layerboot.cfg"), EFI_FILE_MODE_READ, 0);
    }
    if (status == EFI_SUCCESS) {
        efi_file_info info;
        status = efi_get_info(file, &info);
        char config_text[LAYER_CONFIG_MAX];
        if (status == EFI_SUCCESS && (info.file_size == 0 || info.file_size > sizeof(config_text) ||
            (info.attribute & EFI_FILE_DIRECTORY) != 0)) {
            status = EFI_COMPROMISED_DATA;
        }
        if (status == EFI_SUCCESS) {
            status = efi_read_exact(file, config_text, (size_t)info.file_size);
        }
        if (status == EFI_SUCCESS) {
            status = efi_expect_eof(file);
        }
        if (status == EFI_SUCCESS && !layer_parse_config(config_text, (size_t)info.file_size, config)) {
            status = EFI_COMPROMISED_DATA;
        }
    }
    return efi_close_file(root, efi_close_file(file, status));
}

static efi_status find_source(efi_boot_services *bs, efi_handle esp, const layer_config *config, efi_handle *source)
{
    return efi_find_source(bs, esp, config->volume, source);
}

static efi_status open_boot_file(efi_boot_services *bs, efi_handle controller, efi_handle *partition,
                                 efi_file **selected)
{
    size_t parent_size;
    const uint8_t *parent = efi_get_path(bs, controller, &parent_size);
    if (parent == NULL) {
        return EFI_NOT_FOUND;
    }
    efi_handle *handles = NULL;
    size_t count = 0;
    efi_status status = bs->locate_handle_buffer(EFI_BY_PROTOCOL, &efi_simple_fs_guid, NULL, &count, &handles);
    if (status != EFI_SUCCESS) {
        return status;
    }
    status = EFI_NOT_FOUND;
    for (size_t index = 0; index < count; ++index) {
        size_t size;
        const uint8_t *path = efi_get_path(bs, handles[index], &size);
        if (!layer_path_is_partition(parent, parent_size, path, size) || !efi_logical_partition(bs, handles[index])) {
            continue;
        }
        efi_file *root = NULL;
        efi_file *file = NULL;
        efi_status current = efi_open_root(bs, handles[index], &root);
        if (current == EFI_SUCCESS) {
            uint16_t name[sizeof(boot_file)];
            efi_widen(name, boot_file);
            current = root->open(root, &file, name, EFI_FILE_MODE_READ, 0);
        }
        current = efi_close_file(root, current);
        if (current == EFI_NOT_FOUND) {
            efi_close_file(file, current);
            continue;
        }
        if (current != EFI_SUCCESS || *selected != NULL) {
            status = efi_close_file(file, current != EFI_SUCCESS ? current : EFI_ACCESS_DENIED);
            break;
        }
        *selected = file;
        *partition = handles[index];
        status = EFI_SUCCESS;
    }
    bs->free_pool(handles);
    return status;
}

static efi_status snapshot_boot_image(efi_boot_services *bs, efi_file *file, void **buffer, size_t *length)
{
    efi_file_info info;
    efi_status status = efi_get_info(file, &info);
    if (status != EFI_SUCCESS) {
        return status;
    }
    if (info.file_size < 64 || info.file_size > MAX_BOOT_IMAGE || (info.attribute & EFI_FILE_DIRECTORY) != 0) {
        return EFI_BAD_BUFFER_SIZE;
    }
    *length = (size_t)info.file_size;
    status = bs->allocate_pool(EFI_LOADER_DATA, *length, buffer);
    if (status == EFI_SUCCESS) {
        status = efi_read_exact(file, *buffer, *length);
    }
    if (status == EFI_SUCCESS) {
        status = efi_expect_eof(file);
    }
    if (status == EFI_SUCCESS && !layer_is_efi_application(*buffer, *length)) {
        status = EFI_UNSUPPORTED;
    }
    return status;
}

static efi_status make_boot_path(efi_boot_services *bs, efi_handle partition, uint8_t **out)
{
    size_t size;
    const uint8_t *path = efi_get_path(bs, partition, &size);
    if (path == NULL) {
        return EFI_NOT_FOUND;
    }
    size_t capacity = size + 4 + 2 * sizeof(boot_file);
    void *storage = NULL;
    efi_status status = bs->allocate_pool(EFI_LOADER_DATA, capacity, &storage);
    if (status != EFI_SUCCESS) {
        return status;
    }
    *out = storage;
    if (layer_file_path(*out, capacity, path, size, boot_file) == 0) {
        return EFI_COMPROMISED_DATA;
    }
    const uint8_t *remainder = *out;
    efi_handle located = NULL;
    status = bs->locate_device_path(&efi_simple_fs_guid, &remainder, &located);
    if (status == EFI_SUCCESS && (located != partition || remainder != *out + size - 4)) {
        status = EFI_ACCESS_DENIED;
    }
    return status;
}

static efi_status launch(efi_boot_services *bs, efi_handle self, efi_handle controller, const efi_guid *esp_id,
                         const layer_config *config, const uint16_t **stage)
{
    efi_handle partition = NULL;
    efi_file *file = NULL;
    *stage = WIDE("virtual BOOTX64.EFI not uniquely accessible");
    efi_status status = open_boot_file(bs, controller, &partition, &file);
    void *buffer = NULL;
    size_t length = 0;
    uint8_t *path = NULL;
    if (status == EFI_SUCCESS) {
        *stage = WIDE("virtual BOOTX64.EFI is not a readable x64 application");
        status = snapshot_boot_image(bs, file, &buffer, &length);
    }
    status = efi_close_file(file, status);
    if (status == EFI_SUCCESS) {
        *stage = WIDE("virtual boot partition path rejected");
        status = make_boot_path(bs, partition, &path);
    }
    efi_handle child = NULL;
    if (status == EFI_SUCCESS) {
        *stage = WIDE("LoadImage rejected virtual BOOTX64.EFI");
        status = bs->load_image(0, self, path, buffer, length, &child);
    }
    if (buffer != NULL) {
        bs->free_pool(buffer);
    }
    if (path != NULL) {
        bs->free_pool(path);
    }
    if (status == EFI_SUCCESS) {
        void *interface = NULL;
        status = bs->handle_protocol(child, &efi_loaded_image_guid, &interface);
        if (status == EFI_SUCCESS && (interface == NULL ||
            ((const efi_loaded_image *)interface)->device_handle != partition)) {
            status = EFI_ACCESS_DENIED;
        }
    }
    layer_acpi_node node = {0};
    if (status == EFI_SUCCESS) {
        *stage = WIDE("cannot enumerate the CloudOS storage adapter via ACPI");
        status = layer_acpi_install(bs, &node, esp_id, config->volume, config->dir, config->image);
    }
    if (status == EFI_SUCCESS) {
        *stage = WIDE("virtual BOOTX64.EFI returned");
        size_t exit_size = 0;
        uint16_t *exit_data = NULL;
        status = bs->start_image(child, &exit_size, &exit_data);
        if (exit_data != NULL) {
            bs->free_pool(exit_data);
        }
    }
    efi_status remove_status = layer_acpi_remove(&node);
    if (remove_status != EFI_SUCCESS) {
        *stage = WIDE("could not remove CloudOS adapter after boot application returned");
        status = remove_status;
    }
    if (child != NULL) {
        bs->unload_image(child);
    }
    return status;
}

static efi_status load_driver(efi_boot_services *bs, efi_handle self, efi_handle source,
                              const layer_config *config, efi_handle *driver, efi_handle *controller)
{
    efi_status status = bs->load_image(0, self, NULL, embedded_disk_driver, embedded_disk_driver_size, driver);
    if (status != EFI_SUCCESS) {
        return status;
    }
    size_t exit_size = 0;
    uint16_t *exit_data = NULL;
    status = bs->start_image(*driver, &exit_size, &exit_data);
    if (exit_data != NULL) {
        bs->free_pool(exit_data);
    }
    if (status != EFI_SUCCESS) {
        return status;
    }
    void *interface = NULL;
    status = bs->handle_protocol(*driver, &layer_disk_control_guid, &interface);
    if (status != EFI_SUCCESS || interface == NULL) {
        return status != EFI_SUCCESS ? status : EFI_UNSUPPORTED;
    }
    const layer_disk_control *control = interface;
    return control->attach(source, config, controller);
}

efi_status EFIAPI efi_main(efi_handle image, efi_system_table *system)
{
    if (cloudos_image_entry != efi_main) {
        return EFI_LOAD_ERROR;
    }
    efi_boot_services *bs = system->boot_services;
    layer_config config;
    efi_guid esp_id;
    efi_handle source = NULL;
    efi_handle driver = NULL;
    efi_handle controller = NULL;
    void *interface = NULL;
    const uint16_t *stage = WIDE("cannot read loaded image device");
    efi_status status = bs->handle_protocol(image, &efi_loaded_image_guid, &interface);
    if (status == EFI_SUCCESS && interface == NULL) {
        status = EFI_NOT_FOUND;
    }
    if (status == EFI_SUCCESS) {
        const efi_loaded_image *loaded = interface;
        stage = WIDE("invalid or missing ESP layerboot.cfg");
        status = read_config(bs, loaded->device_handle, &config, &esp_id);
        if (status == EFI_SUCCESS) {
            stage = WIDE("image GPT volume missing, ambiguous, or not usable");
            status = find_source(bs, loaded->device_handle, &config, &source);
        }
    }
    if (status == EFI_SUCCESS) {
        stage = WIDE("boot-service driver or qcow2 chain rejected");
        status = load_driver(bs, image, source, &config, &driver, &controller);
    }
    if (status == EFI_SUCCESS) {
        stage = WIDE("cannot connect only the virtual disk");
        status = bs->connect_controller(controller, NULL, NULL, 1);
    }
    if (status == EFI_SUCCESS) {
        status = launch(bs, image, controller, &esp_id, &config, &stage);
    }
    if (driver != NULL) {
        efi_status cleanup = bs->unload_image(driver);
        if (cleanup != EFI_SUCCESS && cleanup != EFI_INVALID_PARAMETER) {
            show(system, WIDE("disk driver retained; unload is not yet safe"), cleanup);
            if (status == EFI_SUCCESS) {
                status = cleanup;
            }
        }
    }
    show(system, stage, status);
    return status;
}
