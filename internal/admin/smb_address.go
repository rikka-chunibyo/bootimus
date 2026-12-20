package admin

import (
	"context"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"bootimus/internal/models"
)

type smbAddressCache struct {
	mu      sync.Mutex
	entries map[string]smbAddressEntry
}
type smbAddressEntry struct {
	file    os.FileInfo
	address string
}

// Inspect only the startup script when the patch fingerprint has drifted.
// Existing installations have no separate record of the embedded address.
func (h *Handler) describeSMBPatch(img *models.Image) {
	if !img.SMBInstallEnabled {
		return
	}
	img.SMBUnpatchAvailable = h.smbUnpatchAvailable(img.Filename)
	img.SMBNeedsRepatch = h.computeSMBPatchFingerprint(img) != img.SMBPatchFingerprint
	if !img.SMBNeedsRepatch || h.serverAddr == "" {
		return
	}
	img.SMBCurrentServer = h.serverAddr
	path := h.extractedBootWimPath(img.Filename)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	cache := &h.smbAddresses
	cache.mu.Lock()
	entry, ok := cache.entries[path]
	cache.mu.Unlock()
	if !ok || !os.SameFile(info, entry.file) || info.Size() != entry.file.Size() || !info.ModTime().Equal(entry.file.ModTime()) {
		entry = smbAddressEntry{file: info, address: readSMBAddress(path)}
		cache.mu.Lock()
		if cache.entries == nil || len(cache.entries) >= 256 {
			cache.entries = make(map[string]smbAddressEntry)
		}
		cache.entries[path] = entry
		cache.mu.Unlock()
	}
	if entry.address != "" && entry.address != h.serverAddr {
		img.SMBStaleServer = entry.address
	}
}

func readSMBAddress(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Bootimus patches index 2 for Windows Setup and index 1 for single-image WinPE.
	for _, index := range []string{"2", "1"} {
		cmd := exec.CommandContext(ctx, "wimlib-imagex", "extract", path, index, "Windows/System32/startnet.cmd", "--to-stdout")
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			return ""
		}
		data, err := io.ReadAll(io.LimitReader(out, 64<<10))
		out.Close()
		if cmd.Wait() != nil || err != nil {
			continue
		}
		return startupSMBAddress(string(data))
	}
	return ""
}

func startupSMBAddress(script string) string {
	for _, line := range strings.Split(script, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.EqualFold(strings.Join(fields[:3], " "), "net use Z:") || !strings.HasPrefix(fields[3], `\\`) {
			continue
		}
		host, share, ok := strings.Cut(fields[3][2:], `\`)
		if ip, err := netip.ParseAddr(host); ok && share != "" && err == nil {
			return ip.String()
		}
	}
	return ""
}
