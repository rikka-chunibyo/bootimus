#!/bin/bash
# Use the pinned source and checksum from build-usb-bootstrap.sh.
# Requires syslinux, syslinux-common, mtools, dosfstools and xorriso.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
dst=$root/bootloaders/default
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
if [[ -z ${IPXE_SRC:-} ]]; then
  sed -n '/^revision=/,/^tar xzf/p' "$root/scripts/build-usb-bootstrap.sh" > fetch.sh
  source fetch.sh
  IPXE_SRC=$tmp/src
fi
cd "$IPXE_SRC"
if ! grep -q http_format_offset net/tcp/httpcore.c; then patch -p2 <"$root/scripts/ipxe-http-range.patch"; fi
if ! grep -q bootimus_efi_memory core/memmap_settings.c; then patch -p2 <"$root/scripts/ipxe-efi-memory.patch"; fi
printf '#define MEMMAP_SETTINGS\n#define CPUID_SETTINGS\n' >config/local/settings.h
printf '#define CONSOLE_SERIAL\n' >config/local/console.h
printf '#define PARAM_CMD\n#define FORM_CMD\n#define DOWNLOAD_PROTO_HTTPS\n#define CPUID_CMD\n#define CONSOLE_CMD\n' >config/local/general.h
make -j"${JOBS:-3}" bin-i386-pcbios/ipxe-legacy.lkrn
cp bin-i386-pcbios/ipxe-legacy.lkrn "$tmp/ipxe.krn"
make -j"${JOBS:-3}" EMBED="$dst/compat.ipxe" bin-i386-pcbios/{undionly.kpxe,undionly.kkpxe,ipxe.pxe,ipxe-legacy.pxe,ipxe.lkrn} bin-i386-efi/ipxe.efi bin-x86_64-efi/{snponly,snp,ipxe}.efi
bash "$root/scripts/check-bios-loader.sh" bin-i386-pcbios/{undionly.kpxe,undionly.kkpxe,ipxe.pxe,ipxe-legacy.pxe,ipxe.lkrn,ipxe-legacy.lkrn}
cp bin-i386-pcbios/{undionly.kpxe,undionly.kkpxe,ipxe.pxe,ipxe-legacy.pxe,ipxe.lkrn} bin-x86_64-efi/{snponly,snp}.efi "$dst/"
cp bin-i386-efi/ipxe.efi "$dst/ia32.efi"
cp bin-x86_64-efi/ipxe.efi "$dst/bootimus.efi"
cp "$dst/compat.ipxe" "$dst/embed.ipxe"
cd "$tmp"
mkdir cd
truncate -s 1440K cd/boot.img
mkfs.fat cd/boot.img
syslinux --install cd/boot.img
printf 'DEFAULT bootimus\nLABEL bootimus\n  LINUX ipxe.krn\n  INITRD autoexec.ipxe\n' >syslinux.cfg
python3 -c 'print("#!ipxe\n# BOOTIMUS_USB_SCRIPT_V1".ljust(2047, "."))' >autoexec.ipxe
mcopy -o -i cd/boot.img autoexec.ipxe syslinux.cfg "${SYSLINUX_LIB:-/usr/lib/syslinux}/modules/bios/ldlinux.c32" ipxe.krn ::/
xorriso -as mkisofs -quiet -b boot.img -o boot.iso cd
gzip -n -9 -c boot.iso >"$root/internal/usbboot/boot.iso.gz"
cp "$dst/undionly.kpxe" "$root/bootloaders/secureboot-official-snp/"
