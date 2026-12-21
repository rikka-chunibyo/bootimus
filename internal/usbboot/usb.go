// Package usbboot generates a hybrid BIOS and x86-64 UEFI disk in memory.
package usbboot

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"
	"sync"
)

//go:embed disk.img.gz
var compressed []byte

//go:embed start.ipxe
var script string

const Size = 16 << 20
const scriptSize = 2048

var marker = []byte("#!ipxe\n# BOOTIMUS_USB_SCRIPT_V1")
var label = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func ValidHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Is4() && !ip.IsUnspecified() && !ip.IsLoopback() && !ip.IsMulticast() && host != "255.255.255.255"
	}
	if len(host) > 253 || strings.EqualFold(host, "localhost") || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

// The build script reserves one contiguous file shared by both loaders.
var template = sync.OnceValues(func() ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	disk := make([]byte, Size)
	_, err = io.ReadFull(z, disk)
	if err != nil {
		return nil, err
	}
	if _, err := z.Read(make([]byte, 1)); err != io.EOF {
		return nil, fmt.Errorf("invalid USB disk length or checksum")
	}
	return disk, nil
})

func Image(host string, port int) (io.Reader, error) {
	if !ValidHost(host) || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid Bootimus HTTP endpoint")
	}
	disk, err := template()
	if err != nil {
		return nil, err
	}
	start := bytes.Index(disk, marker)
	data := strings.Replace(script, "@TARGET@", fmt.Sprintf("%s:%d", host, port), 1)
	if start < 0 || len(data)+2 > scriptSize || start+scriptSize > len(disk) || disk[start+scriptSize-1] != '\n' {
		return nil, fmt.Errorf("invalid USB template")
	}
	slot := bytes.Repeat([]byte{' '}, scriptSize)
	copy(slot, data+"#")
	slot[scriptSize-1] = '\n'
	return io.MultiReader(bytes.NewReader(disk[:start]), bytes.NewReader(slot), bytes.NewReader(disk[start+scriptSize:])), nil
}

//go:embed boot.iso.gz
var optical []byte

func Legacy(host string, port int, floppy, diagnostics bool) ([]byte, error) {
	if !ValidHost(host) || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid endpoint")
	}
	z, err := gzip.NewReader(bytes.NewReader(optical))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	b, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	i := bytes.Index(b, marker)
	data := strings.Replace(script, "@TARGET@", fmt.Sprintf("%s:%d", host, port), 1)
	if diagnostics {
		data = strings.Replace(data, ":network", `:diag
ifstat ||
dhcp || goto report
:report
ifstat ||
route ||
echo Client ${netX/mac} IP ${netX/ip} server ${target}
echo Platform ${platform} architecture ${buildarch} memory ${memsize}
menu Network diagnostics
item diag Retry DHCP
item network Connect to Bootimus
item leave Return to firmware
choose action || goto leave
goto ${action}
:network`, 1)
	}
	if i < 0 || i+scriptSize > len(b) || len(data)+2 > scriptSize {
		return nil, fmt.Errorf("invalid legacy media")
	}
	copy(b[i:], data+"#")
	if floppy {
		// Boot catalog entry points at the emulated 1.44 MiB floppy.
		cat := int(binary.LittleEndian.Uint32(b[17*2048+71:])) * 2048
		start := int(binary.LittleEndian.Uint32(b[cat+40:])) * 2048
		if start <= 0 || start+1440*1024 > len(b) {
			return nil, fmt.Errorf("bad floppy offset")
		}
		return b[start : start+1440*1024], nil
	}
	return b, nil
}
