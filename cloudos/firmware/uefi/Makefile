CLANG ?= clang
LLD ?= ld.lld -flavor link
HOST_CC ?= $(CLANG)

.DEFAULT_GOAL := all
.DELETE_ON_ERROR:

WARNINGS := -Wall -Wextra -Werror
HOST_FLAGS := -std=c11 $(WARNINGS) -O2
TARGET := --target=x86_64-pc-windows-msvc
EFI_FLAGS := $(TARGET) -std=c11 $(WARNINGS) -O2 -ffreestanding -fno-stack-protector \
	-mno-stack-arg-probe -mno-red-zone -fno-ident -fno-asynchronous-unwind-tables
LINK_FLAGS := /nologo /nodefaultlib /machine:x64 /fixed:no /timestamp:0 /opt:ref

QCOW := ../qcow2/qcow2.c
APP := build/CloudOSLayer.efi
DRIVER := build/CloudOSLayerDisk.efi
COMMON := build/layerboot.obj build/efi_support.obj build/layer_disk_guid.obj build/freestanding.obj
DRIVER_OBJS := build/disk_driver.obj build/virtual_disk.obj build/fat_source.obj build/ntfs_source.obj build/qcow2.obj $(COMMON)
APP_OBJS := build/main.obj build/ssdt.obj build/disk_image.obj $(COMMON)

ifeq ($(OS),Windows_NT)
EXE := .exe
PYTHON ?= python
MAKE_BUILD_DIR := cmd.exe /d /c "if not exist build mkdir build"
else
PYTHON ?= python3
MAKE_BUILD_DIR := mkdir -p build
endif

HOST_TESTS := build/layerboot-tests$(EXE) build/fat-source-tests$(EXE) build/virtual-disk-tests$(EXE) \
	build/source-selection-tests$(EXE) build/ntfs-source-tests$(EXE) build/handoff-record-tests$(EXE)
VIRTUAL_TEST_SRCS := virtual_disk.c efi_support.c layerboot.c fat_source.c ntfs_source.c layer_disk_guid.c $(QCOW)
VIRTUAL_TEST_HEADERS := $(wildcard *.h) ../qcow2/qcow2.h

.PHONY: all test verify
all: $(APP)

test: $(HOST_TESTS)
	./build/layerboot-tests$(EXE)
	./build/fat-source-tests$(EXE)
	./build/virtual-disk-tests$(EXE)
	./build/source-selection-tests$(EXE)
	./build/ntfs-source-tests$(EXE)
	./build/handoff-record-tests$(EXE)

verify: all test
	$(PYTHON) test_pe.py $(APP) $(DRIVER)

$(APP): $(APP_OBJS) Makefile
	$(LLD) $(LINK_FLAGS) /subsystem:efi_application /entry:efi_main /out:$@ $(APP_OBJS)

$(DRIVER): $(DRIVER_OBJS) Makefile
	$(LLD) $(LINK_FLAGS) /subsystem:efi_boot_service_driver /entry:disk_driver_main /out:$@ $(DRIVER_OBJS)

build/%.obj: %.c Makefile | build
	$(CLANG) $(EFI_FLAGS) -MMD -MP -MF build/$*.d -c $< -o $@

build/qcow2.obj: $(QCOW) Makefile | build
	$(CLANG) $(EFI_FLAGS) -MMD -MP -MF build/qcow2.d -c $< -o $@

build/ssdt.obj: ../handoffnode/ssdt.c ../handoffnode/ssdt.h Makefile | build
	$(CLANG) $(EFI_FLAGS) -MMD -MP -MF build/ssdt.d -c $< -o $@

build/handoff-record-tests$(EXE): ../handoffnode/test_record.c ../handoffnode/record.h Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $< -o $@

build/disk_image.obj: disk_image.S $(DRIVER) Makefile | build
	$(CLANG) $(TARGET) -c $< -o $@

build/layerboot-tests$(EXE): test_layerboot.c layerboot.c layerboot.h Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $(filter %.c,$^) -o $@

build/fat-source-tests$(EXE): test_fat_source.c fat_source.c fat_source.h layerboot.h Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $(filter %.c,$^) -o $@

build/virtual-disk-tests$(EXE): test_virtual_disk.c $(VIRTUAL_TEST_SRCS) $(VIRTUAL_TEST_HEADERS) Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $(filter %.c,$^) -o $@

build/source-selection-tests$(EXE): test_source_selection.c efi_support.c layerboot.c efi.h efi_support.h layerboot.h Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $(filter %.c,$^) -o $@

build/ntfs-source-tests$(EXE): test_ntfs_source.c $(VIRTUAL_TEST_SRCS) $(VIRTUAL_TEST_HEADERS) Makefile | build
	$(HOST_CC) $(HOST_FLAGS) $(filter %.c,$^) -o $@

build:
	$(MAKE_BUILD_DIR)

-include $(wildcard build/*.d)
