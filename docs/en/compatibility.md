# PXE compatibility

Start with Automatic and wired Ethernet. Open **PXE Debug** and check which stage the machine reached. If it never sent a request, check the firmware network stack, boot order, VLAN and DHCP relay first. Bootimus cannot change a firmware setting remotely.

In **Clients**, edit the machine by its wired MAC address. Use **Try once** to test a profile. It expires after 15 minutes or when Bootimus serves the client a menu. A preview does not consume it. A failed download before the menu can retry until expiry. Save a permanent profile after testing.

| Firmware or symptom | Profile | Loader |
| --- | --- | --- |
| BIOS with a working vendor PXE driver | bios | undionly.kpxe |
| BIOS with a broken firmware driver | native | ipxe.pxe |
| Older BIOS stalls during handoff | vintage | old.pxe (undionly.kkpxe) |
| Older PCI NIC or broken TFTP negotiation | maximum | boot.pxe (ipxe-legacy.pxe) |
| x64 UEFI | modern | bootimus.efi |
| x64 UEFI drops Ethernet | snp or snp-all | snponly.efi uses the boot NIC, snp.efi tries all firmware NICs |
| 32-bit UEFI | ia32 | ia32.efi |
| Secure Boot | signed or signed-snp | Official signed sets, subject to firmware trust and OS support |

Vintage and Maximum use short filenames, classic 512-byte TFTP without option negotiation for the first transfer, and a basic text menu with network diagnostics. Maximum also omits DHCP options 43, 66, 67 and 97. Change individual options one at a time. External DHCP servers that supply their own boot filename must be configured there. Leave BOOTIMUS_PXE_PROFILE unset on mixed fleets. A forced loader must match the client firmware.

The text menu and installer filtering are independent controls. Filtering uses reported hardware capabilities. Missing inventory is inconclusive. A 32-bit loader can run on a 64-bit CPU. Check PAE and memory requirements before installing. Debian 12 i386 is available under **Get Images** for suitable older CPUs.

If firmware PXE fails, use the USB generator. The USB disk supports BIOS and x64 UEFI. The boot CD and 1.44 MB floppy image target BIOS. Write disk images raw and burn the CD as an image. Standalone PXE, EFI and Linux kernel loaders discover the server on the network. Unsigned builds require Secure Boot off.

Server tuning applies to all clients. Use `--tftp-block-size` (default 1456), `BOOTIMUS_TFTP_CLASSIC=true`, `BOOTIMUS_TFTP_TIMEOUT` (1–60 seconds) and `BOOTIMUS_TFTP_RETRIES` (1–30). Prefer per-client fallbacks first.

Rebuild loaders and the CD template with `scripts/build-compat.sh`. The USB disk uses `scripts/build-usb-bootstrap.sh`. Both use pinned iPXE sources. License files are in `internal/usbboot/licenses`.

## Reading a client’s boot compatibility summary

Open **Clients**, choose the wired MAC address, and look under **Hardware**.
The summary uses the last inventory submission. Boot the client again with
the updated loaders to refresh it. A 32-bit UEFI loader can run on a CPU
that supports 64-bit instructions.

RAM at boot is an estimate from the firmware memory map. The UEFI figure
includes memory that the installer can reclaim after leaving boot services.
Reserved memory can make this smaller than installed RAM. A missing reading
is shown as unknown. Bootimus sends whole MiB in `mem_mib` and stores bytes.
The legacy `memsize` API field still accepts bytes.

PXE Debug uses the architecture reported by DHCP before suggesting a
loader. If that information is missing or unsupported, use Automatic.
A basic text profile intentionally skips the graphical theme.

## Compatibility wizard

Open **Clients**, select the machine and click **Start Compatibility Wizard**.
For a machine that has never reached the menu, open **PXE Debug**, enter its
wired MAC address and select **Show recent attempts** to access the same controls.
Only admins can run the wizard. Bootimus needs to be the proxyDHCP responder
to select loaders. These tests use unsigned x86 loaders.

1. Start the wizard and manually network boot the selected computer.
2. If it stalls, check the latest event. Wait at least 15 seconds after the
   previous discovery and network boot again. A new firmware DHCP discovery
   with a different transaction ID advances the profile. Retransmissions and
   iPXE chain requests do not count as new boots. Firmware that reuses the
   same ID may need a full power cycle.
3. Bootimus serves a test menu without installers. When iPXE runs the menu
   confirmation, Bootimus saves the profile and ends the wizard. If the NIC
   already runs iPXE, the wizard confirms the menu without changing the profile.
   Confirmation checks script execution, not keyboard input or OS installation.

**Pause** keeps the test menu in place. **Resume** and **Retry current profile**
repeat the current step. **Cancel** ends the test without saving a new profile.
Running, paused and exhausted sessions expire 30 minutes after starting. A
server restart ends unfinished sessions. Normal boot rules, including pending
Next Boot and disk imaging actions, resume after the wizard ends.

**Test Again** runs another search. **Restore Original Settings** restores the
profile from before the first successful test. The profile and restore point
survive restarts. No other client settings are changed.
