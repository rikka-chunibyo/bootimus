package tools

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bootimus/internal/storage/storagetest"

	"github.com/kdomanski/iso9660"
)

func TestRescuezillaToolRetainsISOAndUsesCasper(t *testing.T) {
	store := storagetest.New(t)
	manager := NewManager(store, t.TempDir())
	if err := manager.SeedTools(); err != nil {
		t.Fatal(err)
	}
	tool, err := store.GetBootTool("rescuezilla")
	if err != nil {
		t.Fatal(err)
	}
	definition := GetDefinition(tool.Name)
	if definition.SHA256 == "" {
		t.Fatal("Rescuezilla has no pinned release checksum")
	}
	writer, err := iso9660.NewWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Cleanup()
	for path, contents := range map[string]string{
		"casper/vmlinuz": "test kernel", "casper/initrd.lz": "test initrd", "unrelated.txt": "skip",
	} {
		if err := writer.AddFile(strings.NewReader(contents), path); err != nil {
			t.Fatal(err)
		}
	}
	var iso bytes.Buffer
	if err := writer.WriteTo(&iso, "RESCUE"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(iso.Bytes())
	}))
	defer server.Close()
	tool.DownloadURL = server.URL + "/test.iso"
	tool.Enabled = true
	if err := store.SaveBootTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := manager.Download(tool.Name, nil); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("wrong ISO download error: %v", err)
	}
	if manager.IsDownloaded(tool.Name) {
		t.Fatal("unverified ISO was published")
	}
	previousChecksum := definition.SHA256
	definition.SHA256 = fmt.Sprintf("%x", sha256.Sum256(iso.Bytes()))
	t.Cleanup(func() { definition.SHA256 = previousChecksum })

	if err := manager.Download(tool.Name, nil); err != nil {
		t.Fatal(err)
	}
	dir := manager.ToolDir(tool.Name)
	savedISO, err := os.ReadFile(filepath.Join(dir, "rescuezilla.iso"))
	if err != nil || !bytes.Equal(savedISO, iso.Bytes()) {
		t.Fatalf("Retained ISO is missing or changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated.txt")); !os.IsNotExist(err) {
		t.Fatalf("unrelated ISO files should not be extracted: %v", err)
	}
	if !manager.IsDownloaded(tool.Name) {
		t.Fatal("verified tool was not marked downloaded")
	}
	enabled := manager.GetEnabledTools("http://bootimus:8080")
	if len(enabled) != 1 || enabled[0].Name != tool.Name ||
		enabled[0].KernelURL != "http://bootimus:8080/tools/rescuezilla/casper/vmlinuz" ||
		enabled[0].InitrdURL != "http://bootimus:8080/tools/rescuezilla/casper/initrd.lz" ||
		!strings.Contains(enabled[0].BootParams, "iso-url=http://bootimus:8080/tools/rescuezilla/rescuezilla.iso") {
		t.Fatalf("unexpected PXE tool: %+v", enabled)
	}
}
