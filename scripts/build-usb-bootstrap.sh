#!/usr/bin/env bash
# Requires gcc, make, liblzma-dev, curl, syslinux, syslinux-common, mtools,
# dosfstools, util-linux (sfdisk), gzip and Python 3. No loop device required.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
revision=39a440d082a65a5b8e11e734cd6caf0991b70771
if [[ -n ${IPXE_TARBALL:-} ]]; then cp "$IPXE_TARBALL" src.tgz; else
curl -fsSL "https://codeload.github.com/ipxe/ipxe/tar.gz/$revision" -o src.tgz
fi
echo 'a03d85e4c7f9704b8c9001d84dd33a51dc7d98ef9d465988ef4dc82aeff1a87a  src.tgz' | sha256sum -c -
tar xzf src.tgz --strip-components=1
patch -p1 <"$root/scripts/ipxe-http-range.patch"
patch -p1 <"$root/scripts/ipxe-efi-memory.patch"
printf '#define MEMMAP_SETTINGS\n#define CPUID_SETTINGS\n' >src/config/local/settings.h
printf '#define CONSOLE_SERIAL\n' >src/config/local/console.h
printf '#define PARAM_CMD\n#define FORM_CMD\n#define DOWNLOAD_PROTO_HTTPS\n#define CPUID_CMD\n#define CONSOLE_CMD\n' >src/config/local/general.h
make -C src -j"${JOBS:-4}" bin-i386-pcbios/ipxe.lkrn bin-x86_64-efi/ipxe-legacy.efi
bash "$root/scripts/check-bios-loader.sh" src/bin-i386-pcbios/ipxe.lkrn

# The active FAT16 partition serves both Syslinux and removable-media UEFI.
lib=${SYSLINUX_LIB:-/usr/lib/syslinux}
truncate -s 0 fat.img disk.img
truncate -s 16M disk.img
printf 'label: dos\nstart=2048,type=0e,bootable\n' | sfdisk disk.img
dd if="$lib/mbr/mbr.bin" of=disk.img conv=notrunc bs=440 count=1
truncate -s 15M fat.img
mkfs.fat -F 16 -h 2048 -n BOOTIMUS fat.img
syslinux --install fat.img
printf 'DEFAULT bootimus\nLABEL bootimus\n  LINUX ipxe.krn\n  INITRD autoexec.ipxe\n' >syslinux.cfg
python3 -c 'print("#!ipxe\n# BOOTIMUS_USB_SCRIPT_V1".ljust(2047, "."))' >autoexec.ipxe
mcopy -o -i fat.img autoexec.ipxe syslinux.cfg "$lib/modules/bios/ldlinux.c32" ::/
mcopy -i fat.img src/bin-i386-pcbios/ipxe.lkrn ::/ipxe.krn
mmd -i fat.img ::/EFI ::/EFI/BOOT
mcopy -i fat.img src/bin-x86_64-efi/ipxe-legacy.efi ::/EFI/BOOT/BOOTX64.EFI
dd if=fat.img of=disk.img bs=1M seek=1 conv=notrunc
gzip -n -9 -c disk.img >"$root/internal/usbboot/disk.img.gz"
