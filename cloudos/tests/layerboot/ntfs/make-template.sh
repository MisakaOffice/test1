#!/bin/sh
set -eu

assets=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"

${CC:-cc} -std=gnu11 -O2 -Wall -Wextra -Werror $(pkg-config --cflags libntfs-3g) \
    "$assets/template.c" -o make-template $(pkg-config --libs libntfs-3g)
truncate -s 6G volume.img
mkntfs -F -Q -T -s 512 -c 4096 -p 18432 -L CLOUDOSQA volume.img >&2
./make-template >template.bin
gzip -n -c template.bin
