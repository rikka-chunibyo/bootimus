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

func TestHirensToolInstallsWinPEBootFiles(t *testing.T) {
	store := storagetest.New(t)
	manager := NewManager(store, t.TempDir())
	if err := manager.SeedTools(); err != nil {
		t.Fatal(err)
	}
	tool, err := store.GetBootTool("hirens")
	if err != nil {
		t.Fatal(err)
	}
	definition := GetDefinition(tool.Name)
	if definition.BootMethod != BootMethodWimboot || definition.SHA256 == "" {
		t.Fatalf("unexpected Hiren's definition: %+v", definition)
	}

	writer, err := iso9660.NewWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Cleanup()
	assets := []string{definition.KernelPath, WinPEBCDPath, WinPEBootSDIPath}
	for _, name := range append(assets, "unrelated.txt") {
		if err := writer.AddFile(strings.NewReader(name), strings.ToUpper(name)); err != nil {
			t.Fatal(err)
		}
	}
	var image bytes.Buffer
	if err := writer.WriteTo(&image, "TESTWINPE"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(image.Bytes())
	}))
	defer server.Close()

	tool.DownloadURL = server.URL + "/test.iso"
	tool.Enabled = true
	if err := store.SaveBootTool(tool); err != nil {
		t.Fatal(err)
	}
	checksum := definition.SHA256
	definition.SHA256 = fmt.Sprintf("%x", sha256.Sum256(image.Bytes()))
	t.Cleanup(func() { definition.SHA256 = checksum })
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "unavailable"))
	if err := manager.Download(tool.Name, nil); err != nil {
		t.Fatal(err)
	}
	dir := manager.ToolDir(tool.Name)
	for _, name := range assets {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(body) != name {
			t.Fatalf("asset %s: content = %q, error = %v", name, body, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected additional file: %v", err)
	}
	enabled := manager.GetEnabledTools("http://bootimus:8080")
	if len(enabled) != 1 || enabled[0].BootMethod != BootMethodWimboot ||
		enabled[0].KernelURL != "http://bootimus:8080/tools/hirens/sources/boot.wim" ||
		enabled[0].BCDURL != "http://bootimus:8080/tools/hirens/boot/bcd" ||
		enabled[0].BootSDIURL != "http://bootimus:8080/tools/hirens/boot/boot.sdi" {
		t.Fatalf("unexpected enabled tools: %+v", enabled)
	}
	if err := os.Remove(filepath.Join(dir, WinPEBootSDIPath)); err != nil {
		t.Fatal(err)
	}
	if manager.IsDownloaded(tool.Name) || len(manager.GetEnabledTools("http://bootimus:8080")) != 0 {
		t.Fatal("tool is still bootable with boot.sdi missing")
	}
}
