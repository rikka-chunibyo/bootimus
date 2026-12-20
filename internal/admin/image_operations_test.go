package admin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bootimus/internal/extractor"
	"bootimus/internal/models"
	"bootimus/internal/storage/storagetest"

	"github.com/kdomanski/iso9660"
)

func TestRecommendedSettingsExtractCurrentISO(t *testing.T) {
	const filename = "proxmox-ve-test.iso"
	dir := t.TempDir()
	w, err := iso9660.NewWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Cleanup()
	for path, content := range map[string]string{
		"/boot/linux26": "kernel", "/boot/initrd.img": "initrd", "/.disk/info": "Proxmox VE",
	} {
		if err := w.AddFile(strings.NewReader(content), path); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Create(filepath.Join(dir, filename))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteTo(f, "TESTISO"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	store := storagetest.New(t)
	if err := store.SaveDistroProfile(&models.DistroProfile{ProfileID: "proxmox", BootMethod: "kernel"}); err != nil {
		t.Fatal(err)
	}
	previousExtraction := time.Now().Add(-time.Hour)
	if err := store.CreateImage(&models.Image{
		Filename: filename, Distro: "proxmox", BootMethod: "sanboot",
		Extracted: true, ExtractedAt: &previousExtraction, Description: "keep this",
	}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{storage: store, isoDir: dir}
	rec := httptest.NewRecorder()
	h.ApplyRecommendedSettings(rec, httptest.NewRequest(http.MethodPost, "/?filename="+filename, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	got, err := store.GetImage(filename)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Extracted || got.BootMethod != "kernel" || got.Description != "keep this" || !got.ExtractedAt.After(previousExtraction) {
		t.Fatalf("unexpected image state: %+v", got)
	}
	if bootFile, err := os.ReadFile(got.KernelPath); err != nil || string(bootFile) != "kernel" {
		t.Fatalf("kernel = %q, err = %v", bootFile, err)
	}
}

func TestRecommendedSettingsUseSANForCompatibleMedia(t *testing.T) {
	const filename = "memtest-test.iso"
	store := storagetest.New(t)
	if err := store.CreateImage(&models.Image{Filename: filename, BootMethod: "kernel"}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{storage: store, isoDir: t.TempDir()}
	rec := httptest.NewRecorder()
	h.ApplyRecommendedSettings(rec, httptest.NewRequest(http.MethodPost, "/?filename="+filename, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}
	got, err := store.GetImage(filename)
	if err != nil {
		t.Fatal(err)
	}
	if got.BootMethod != "sanboot" || !got.SanbootCompatible || got.Extracted {
		t.Fatalf("unexpected SAN image state: %+v", got)
	}
}

func TestRecommendedSettingsDownloadsNetbootAndExposesProgress(t *testing.T) {
	var bundle bytes.Buffer
	gz := gzip.NewWriter(&bundle)
	tarball := tar.NewWriter(gz)
	for _, name := range []string{"linux", "initrd.gz"} {
		if err := tarball.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(name))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarball.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	started, resume := make(chan struct{}, 1), make(chan struct{})
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-resume
		w.Write(bundle.Bytes())
	}))
	defer mirror.Close()

	const filename = "debian-test.iso"
	dir := t.TempDir()
	imageRoot := filepath.Join(dir, "debian-test")
	if err := os.Mkdir(imageRoot, 0755); err != nil {
		t.Fatal(err)
	}
	store := storagetest.New(t)
	if err := store.SaveDistroProfile(&models.DistroProfile{ProfileID: "debian", BootMethod: "kernel"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateImage(&models.Image{
		Filename: filename, Distro: "debian", BootMethod: "sanboot",
		Extracted: true, NetbootRequired: true, NetbootURL: mirror.URL,
	}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{storage: store, isoDir: dir}
	apply := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ApplyRecommendedSettings(rec, httptest.NewRequest(http.MethodPost, "/?filename="+filename, nil))
		return rec
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- apply() }()
	released := false
	defer func() {
		if !released {
			close(resume)
			<-result
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("recommended action did not start the netboot download")
	}

	rec := httptest.NewRecorder()
	h.ImageJobs(rec, httptest.NewRequest(http.MethodGet, "/api/images/jobs", nil))
	var jobs struct {
		Data struct {
			Operations map[string]imageOperationProgress
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	job := jobs.Data.Operations[filename]
	if job.Status != "running" || job.Stage != "Downloading netboot files..." {
		t.Fatalf("unexpected job: %+v", job)
	}
	close(resume)
	released = true
	resultResponse := <-result
	if resultResponse.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resultResponse.Code, resultResponse.Body)
	}
	image, err := store.GetImage(filename)
	if err != nil || image.BootMethod != "kernel" || !image.NetbootAvailable {
		t.Fatalf("image = %+v, err = %v", image, err)
	}
	if got, err := os.ReadFile(filepath.Join(imageRoot, "vmlinuz")); err != nil || string(got) != "linux" {
		t.Fatalf("kernel = %q, err = %v", got, err)
	}
}

func TestBackgroundImageJobReservesBeforeReturning(t *testing.T) {
	h := &Handler{}
	const name = "repatch.iso"
	release := make(chan struct{})
	defer close(release)
	if err := h.executeImageOperation(name, "Patching", true, func(*extractor.ProgressReporter) error {
		<-release
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.extractionMu.RLock()
	job := h.extractionStates[name].snapshot()
	h.extractionMu.RUnlock()
	if job.Status != "running" || job.Stage != "Patching" {
		t.Fatalf("job not visible on acceptance: %+v", job)
	}
	if err := h.runImageOperation(name, "duplicate", nil); err != errImageOperationActive {
		t.Fatalf("duplicate operation: %v", err)
	}
}
