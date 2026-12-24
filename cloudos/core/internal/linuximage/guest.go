package linuximage

import (
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const fixtureUUID = "57ea8793-a365-4b49-a70f-6505c7f43edc"

const initScript = `#!/bin/sh
set -eu
PATH=/bin:/sbin
export PATH
fail() { echo "LINUXIMAGE_FAIL $phase $instance: $*"; poweroff -f; while :; do sleep 1; done; }
trap 'fail init-error' EXIT
phase=unset instance=unset token=unset hostid=unset prev=unset next=unset mode=unset
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev
for arg in $(cat /proc/cmdline); do
  case "$arg" in
    qa.phase=*) phase=${arg#*=};; qa.instance=*) instance=${arg#*=};; qa.token=*) token=${arg#*=};;
    qa.host=*) hostid=${arg#*=};; qa.previous=*) prev=${arg#*=};; qa.next=*) next=${arg#*=};;
    qa.mode=*) mode=${arg#*=};;
  esac
done
[ -d /sys/firmware/efi ] || fail not-uefi
for module in /modules/*.ko; do insmod "$module"; done
until [ -b /dev/vda ] && [ -b /dev/vda3 ]; do sleep 1; done
device= count=0
for sys in /sys/class/block/*; do
  [ -f "$sys/partition" ] || continue
  resolved=$(readlink -f "$sys")
  parent=${resolved%/*}
  disk=/dev/${parent##*/}
  [ "$(cat "$parent/queue/logical_block_size")" = 512 ] || continue
  [ "$(dd if="$disk" bs=1 skip=512 count=8 2>/dev/null)" = 'EFI PART' ] || continue
  number=$(cat "$sys/partition")
  [ "$number" -le 128 ] || continue
  offset=$((1024 + (number-1)*128 + 16))
  guid=$(od -A n -v -t x1 -j "$offset" -N 16 "$disk" | tr -d ' \n')
  if [ "$guid" = "$hostid" ]; then device=/dev/${sys##*/}; count=$((count+1)); fi
done
if [ "$phase" = deny ] && [ "$count" -ne 1 ]; then
  echo "LINUXIMAGE_DENIED $token host-PARTUUID-absent-or-ambiguous"
  poweroff -f
fi
[ "$count" -eq 1 ] || fail host-PARTUUID-absent-or-ambiguous
mkdir -p /host /lower /newroot
case "$phase" in
prepare)
  mke2fs -q -F -t ext4 -E nodiscard -L CLOUDOS-QA "$device" 65536
  mount -t ext4 "$device" /host
  mkdir -p /fixture/bin /fixture/sbin /fixture/persist /fixture/proc /fixture/dev /fixture/run /host/instances/alpha /host/instances/beta
  cp /bin/busybox /fixture/bin/busybox
  ln -s busybox /fixture/bin/sh
  cp /root-init /fixture/sbin/init
  truncate -s 24M /host/lower.ext4
  mke2fs -q -F -t ext4 -U ` + fixtureUUID + ` -d /fixture /host/lower.ext4
  for target in /host/instances/*; do
    cp /host/lower.ext4 "$target/root.ext4"
    mkdir "$target/upper" "$target/work"
  done
  sha256sum /host/lower.ext4 /host/instances/alpha/root.ext4 /host/instances/beta/root.ext4
  sync
  umount /host
  echo "LINUXIMAGE_OK $token $phase $instance"
  poweroff -f
  ;;
boot)
  case "$instance" in alpha|beta) ;; *) fail unknown-instance;; esac
  case "$mode" in
    restore) hostopts=ro,noload;;
    persist) hostopts=rw,noatime;;
    *) fail unknown-layer-mode;;
  esac
  mount -t ext4 -o "$hostopts" "$device" /host
  selected=/host/instances/$instance
  [ -f "$selected/root.ext4" ] || fail missing-instance
  [ "$(blkid "$selected/root.ext4" | sed -n 's/.* UUID="\([^"]*\)".*/\1/p')" = '` + fixtureUUID + `' ] || fail wrong-root-uuid
  lowerdev=$(losetup -f)
  losetup -r "$lowerdev" "$selected/root.ext4"
  mount -t ext4 -o ro,noload "$lowerdev" /lower
  if [ "$mode" = restore ]; then
    layer=/session
    mkdir "$layer"
    mount -t tmpfs -o size=16m,mode=0700 tmpfs "$layer"
    mkdir "$layer/upper" "$layer/work"
  else
    layer=$selected
    [ -d "$layer/upper" ] && [ -d "$layer/work" ] || fail missing-persistent-layer
  fi
  mount -t overlay -o "lowerdir=/lower,upperdir=$layer/upper,workdir=$layer/work" overlay /newroot
  mount -t tmpfs -o size=1m tmpfs /newroot/run
  mkdir /newroot/run/host /newroot/run/lower
  if [ "$mode" = restore ]; then
    mkdir /newroot/run/session
    mount --move /session /newroot/run/session
  fi
  mount --move /host /newroot/run/host
  mount --move /lower /newroot/run/lower
  mount --move /dev /newroot/dev
  mount --move /proc /newroot/proc
  umount /sys
  export instance token prev next lowerdev mode
  exec switch_root /newroot /sbin/init
  ;;
audit)
  mount -t ext4 -o ro,noload "$device" /host
  sha256sum /host/lower.ext4 /host/instances/alpha/root.ext4 /host/instances/beta/root.ext4
  [ "$(cat /host/instances/alpha/upper/persist/value)" = alpha-two ] || fail alpha-upper-incorrect
  [ "$(cat /host/instances/beta/upper/persist/value)" = beta-two ] || fail beta-upper-incorrect
  umount /host
  e2fsck -fn "$device"
  echo "LINUXIMAGE_OK $token $phase $instance"
  poweroff -f
  ;;
*) fail unknown-phase;;
esac
`

const rootInit = `#!/bin/sh
set -eu
bb=/bin/busybox
fail() { echo "LINUXIMAGE_FAIL boot $instance: $*"; "$bb" poweroff -f; while :; do "$bb" sleep 1; done; }
trap 'fail root-error' EXIT
observed=missing
if [ -e /persist/value ]; then observed=$("$bb" cat /persist/value); fi
[ "$observed" = "$prev" ] || fail wrong-previous-state
echo "$next" >/persist/value
"$bb" sync
echo "LINUXIMAGE_ROOT $instance mode=$mode previous=$observed next=$next"
"$bb" mount -o remount,ro /
"$bb" umount -l /run/lower
"$bb" losetup -d "$lowerdev"
"$bb" mount -o remount,ro /run/host
"$bb" sync
echo "LINUXIMAGE_OK $token boot $instance"
"$bb" poweroff -f
`

type archiveInput struct{ name, source string }

func buildInitramfs(destination, userspace, modules string) (result error) {
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	compressor, err := gzip.NewWriterLevel(file, gzip.BestSpeed)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, compressor.Close()) }()
	archive := newArchive(compressor)
	for _, directory := range []string{"bin", "sbin", "lib", "usr", "usr/lib", "etc", "dev", "sys", "proc", "modules"} {
		if err := archive.add(directory, 0040755, nil); err != nil {
			return err
		}
	}
	if err := archive.entry("dev/console", 0020600, nil, 5, 1); err != nil {
		return err
	}
	for _, entry := range []struct{ name, contents string }{{"init", initScript}, {"root-init", rootInit}} {
		if err := archive.add(entry.name, 0100755, []byte(entry.contents)); err != nil {
			return err
		}
	}
	for _, applet := range []string{"sh", "cat", "blkid", "insmod", "mkdir", "mount", "umount", "truncate", "cp", "ln", "sync", "poweroff", "sleep", "sed", "losetup", "switch_root", "sha256sum", "od", "tr", "dd", "readlink"} {
		if err := archive.add("bin/"+applet, 0120777, []byte("busybox")); err != nil {
			return err
		}
	}
	inputs := []archiveInput{{"bin/busybox", "bin/busybox.static"}, {"sbin/mke2fs", "sbin/mke2fs"}, {"sbin/e2fsck", "sbin/e2fsck"}, {"etc/mke2fs.conf", "etc/mke2fs.conf"}, {"lib/ld-musl-x86_64.so.1", "lib/ld-musl-x86_64.so.1"}}
	for _, library := range []string{"libblkid.so.1", "libcom_err.so.2", "libe2p.so.2", "libeconf.so.0", "libext2fs.so.2", "libuuid.so.1"} {
		inputs = append(inputs, archiveInput{"usr/lib/" + library, "usr/lib/" + library})
	}
	for _, input := range inputs {
		data, err := regularBytes(filepath.Join(userspace, filepath.FromSlash(input.source)), 16<<20)
		if err != nil {
			return err
		}
		if err := archive.add(input.name, 0100755, data); err != nil {
			return err
		}
	}
	for index, module := range []string{"drivers/block/virtio_blk.ko", "lib/crc16.ko", "crypto/crc32c_generic.ko", "fs/mbcache.ko", "fs/jbd2/jbd2.ko", "fs/ext4/ext4.ko", "drivers/block/loop.ko", "fs/overlayfs/overlay.ko"} {
		data, err := readModule(filepath.Join(modules, "kernel", filepath.FromSlash(module)))
		if err != nil {
			return err
		}
		if err := archive.add(fmt.Sprintf("modules/%02d-%s", index, path.Base(module)), 0100644, data); err != nil {
			return err
		}
	}
	return archive.close()
}

func readModule(filename string) ([]byte, error) {
	data, err := regularBytes(filename, 12<<20)
	if err == nil {
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return gunzipRegular(strings.TrimSuffix(filename, ".gz")+".gz", 12<<20)
}
