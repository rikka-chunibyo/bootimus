// Package usbboot generates a hybrid BIOS and x86-64 UEFI disk in memory.
package usbboot

import (
	"bytes"
	"compress/gzip"
	_ "embed"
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
