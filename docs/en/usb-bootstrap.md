# Boot a client from USB

Open **Settings → USB Boot Images**. Enter the boot server's LAN IPv4 address or DNS name and HTTP port (normally 8080). Use the address the client can reach. Download the 16 MiB image. The existing automatic discovery download is available separately.

1. Back up the USB drive. Writing the image erases the selected drive.
2. Write `bootimus-usb.img` as a raw disk image to the whole USB drive. Choose DD mode if prompted. Eject the drive.
3. Connect Ethernet. Select USB in the computer's one-time boot menu. The unsigned loader supports Legacy BIOS and x86-64 UEFI with Secure Boot off.
4. iPXE uses DHCP for the client address, reports hardware inventory and opens the server's normal menu. A queued Next Boot or imaging job can start immediately. Check pending actions before testing.

The drive contains no installers or admin credentials. It uses HTTP on a trusted LAN. The client needs a supported wired NIC, DHCP and access to the addresses advertised by the server. No firmware PXE, DHCP boot options or TFTP are required to reach the menu. Individual tools may need other services.

Use a DHCP reservation or a stable DNS name. If the connection fails, the retry menu accepts a replacement `host:port` for this boot. Regenerate the drive to save a new default. If firmware selects USB again after local boot, remove the drive and select the internal disk. Support for individual Macs and USB Ethernet adapters varies.

## Automation and builds

Authenticated readers can download `GET /api/usb/bootstrap` using the server defaults, override them with `?host=boot.lan&port=8080`, or inspect them with `?defaults=1`. Generation runs in memory without disk access to USB devices or runtime build dependencies.

Run `scripts/build-usb-bootstrap.sh` to regenerate the compressed disk template before building Bootimus. The BIOS loader uses Syslinux to start iPXE with the script as an initrd. The EFI loader reads the same FAT file from the drive. The generator replaces its reserved 2048-byte contents while streaming the disk.

The template uses [iPXE 39a440d](https://github.com/ipxe/ipxe/tree/39a440d082a65a5b8e11e734cd6caf0991b70771) and [Ubuntu Syslinux](https://launchpad.net/ubuntu/+source/syslinux/3:6.04~git20190206.bf6db5b4+dfsg1-3.2ubuntu1). See [third-party notices](../../internal/usbboot/licenses/) and the [build script](../../scripts/build-usb-bootstrap.sh) for source versions and build options.
