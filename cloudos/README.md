# cloudos

`cloudos` is the resident Linux base system installed on student PCs.

The MVP uses cloudos to:

- register the terminal with TCI Server;
- keep terminal credentials;
- download and verify qcow2 images;
- materialize qcow2 images onto the local system partition;
- repair Windows 10 UEFI boot entries for the first validation path;
- keep diagnostics available when the guest OS cannot boot.

The first real validation target is Windows 10 UEFI. Legacy BIOS, Windows 11, and Ubuntu LTS are planned after the initial materialization path is proven.
