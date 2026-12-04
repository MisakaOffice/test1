        .section .rdata,"dr"
        .p2align 4
        .globl embedded_disk_driver
embedded_disk_driver:
        .incbin "build/CloudOSLayerDisk.efi"
embedded_disk_driver_end:
        .p2align 3
        .globl embedded_disk_driver_size
embedded_disk_driver_size:
        .quad embedded_disk_driver_end - embedded_disk_driver
