package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bootimus/internal/models"
)

func TestBootReadinessUsesClientInventoryAndManualOverrides(t *testing.T) {
	env := newAccessEnv(t)
	dir := t.TempDir()
	env.server.config.ISODir = dir
	const filename = "ubuntu-desktop-amd64.iso"
	const mac = "02:00:00:00:00:01"
	if err := os.WriteFile(filepath.Join(dir, filename), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, filename), 6*gibibyte); err != nil {
		t.Fatal(err)
	}
	img := &models.Image{Filename: filename, BootMethod: "kernel", Distro: "ubuntu"}
	if err := env.store.CreateImage(img); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SaveHardwareInventory(&models.HardwareInventory{
		MACAddress: mac, BuildArch: "arm64", Memory: 2 * gibibyte,
	}); err != nil {
		t.Fatal(err)
	}
	read := func(query string) []bootReadinessCheck {
		t.Helper()
		code, body := env.do(http.MethodGet, "/api/images/boot-readiness?filename="+filename+query, env.viewer)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
		var result struct {
			Data []bootReadinessCheck
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil || len(result.Data) < 2 {
			t.Fatalf("response = %s, error = %v", body, err)
		}
		return result.Data
	}
	checks := read("&mac=" + mac)
	if checks[0].Level != "warning" || !strings.Contains(checks[0].Message, "ARM64") ||
		checks[1].Level != "warning" || !strings.Contains(checks[1].Message, "2.00 GiB") {
		t.Fatalf("expected hardware mismatch warnings: %+v", checks)
	}
	checks = read("&mac=" + mac + "&arch=x86-64&ram_gib=8")
	if checks[0].Level == "warning" || checks[1].Level == "warning" {
		t.Fatalf("expected manual overrides: %+v", checks)
	}
	img.BootMethod = "nfs"
	if err := env.store.UpdateImage(filename, img); err != nil {
		t.Fatal(err)
	}
	checks = read("&mac=" + mac)
	if checks[1].Level != "info" || !strings.Contains(checks[1].Message, "streams media") {
		t.Fatalf("NFS should not have a full-ISO RAM warning: %+v", checks)
	}

	if len(checks) != 4 || checks[2].Label != "Extraction" || checks[2].Level != "warning" ||
		checks[3].Label != "NFS" || checks[3].Level != "warning" {
		t.Fatalf("expected extraction and disabled NFS warnings: %+v", checks)
	}
	env.server.config.NFSEnabled = true
	img.Extracted = true
	if err := env.store.UpdateImage(filename, img); err != nil {
		t.Fatal(err)
	}
	if checks = read("&mac=" + mac); len(checks) != 3 || checks[2].Label != "Boot files" ||
		!strings.Contains(checks[2].Message, "vmlinuz, initrd, iso") {
		t.Fatalf("missing files should be reported despite the extracted flag: %+v", checks)
	}
	cache := filepath.Join(dir, strings.TrimSuffix(filename, ".iso"))
	if err := os.MkdirAll(filepath.Join(cache, "iso"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vmlinuz", "initrd"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte("boot"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if checks = read("&mac=" + mac); len(checks) != 3 || checks[2].Label != "Boot files" {
		t.Errorf("empty NFS root should trigger a warning: %+v", checks)
	}
	if err := os.WriteFile(filepath.Join(cache, "iso", "rootfs"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	if checks = read("&mac=" + mac); len(checks) != 2 {
		t.Fatalf("ready NFS image should only report architecture and memory: %+v", checks)
	}
	if err := os.Truncate(filepath.Join(dir, filename), 0); err != nil {
		t.Fatal(err)
	}
	if checks = read(""); len(checks) != 3 || checks[2].Label != "Image file" || checks[2].Level != "warning" {
		t.Errorf("empty media should trigger a warning: %+v", checks)
	}
	if err := os.Truncate(filepath.Join(dir, filename), 6*gibibyte); err != nil {
		t.Fatal(err)
	}
	img.BootMethod = "nbd"
	if err := env.store.UpdateImage(filename, img); err != nil {
		t.Fatal(err)
	}
	if checks = read("&mac=" + mac); len(checks) != 3 || checks[2].Label != "NBD" || checks[2].Level != "warning" {
		t.Fatalf("expected disabled NBD warning: %+v", checks)
	}
}

func TestBootReadinessQualifiesUnknownBootMedia(t *testing.T) {
	if got := imageArchitecture("ubuntu-amd64-arm64.iso"); got != "" {
		t.Fatalf("ambiguous ISO reported architecture %s", got)
	}
	mb := MenuBuilder{}
	for _, image := range []*models.Image{
		{BootMethod: "kernel", BootParams: "iso-url=https://mirror.example/rescue.iso"},
		{BootMethod: "kernel", Distro: "windows"},
		{BootMethod: "kernel", BootScript: "chain https://mirror.example/boot.ipxe"},
	} {
		if check := mb.bootMemoryCheck(image, 6*gibibyte, 2*gibibyte); check.Level != "info" {
			t.Fatalf("unexpected RAM warning for %+v: %+v", image, check)
		}
	}
}

func TestExistingWindowsExtractionChecksWIMAndNamedAssets(t *testing.T) {
	dir := t.TempDir()
	image := &models.Image{
		Filename: "win.iso", Distro: "windows", BootMethod: "kernel",
		BCDPath: "boot/bcd", BootSDIPath: "boot/boot.sdi",
	}
	for _, file := range []string{"boot/bcd", "SOURCES/BOOT.WIM"} {
		name := filepath.Join(dir, "win", "iso", file)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("boot"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	missing := missingImageBootFiles(dir, image)
	if len(missing) != 1 || missing[0] != "iso/boot/boot.sdi" {
		t.Fatalf("expected only missing SDI, got %v", missing)
	}
}

func TestProxmoxStartupHeadroom(t *testing.T) {
	mb := &MenuBuilder{}
	img := &models.Image{Distro: "proxmox", Filename: "pve.iso", BootMethod: "kernel"}
	for ram, level := range map[int64]string{0: "info", 2 * gibibyte: "warning", 4 * gibibyte: "info"} {
		if got := mb.bootMemoryCheck(img, 1706178560, ram); got.Level != level {
			t.Fatalf("RAM %d: %+v", ram, got)
		}
	}
}
