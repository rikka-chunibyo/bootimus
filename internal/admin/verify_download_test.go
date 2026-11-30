package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"bootimus/internal/imagescan"
)

func newDownloadTestServer(t *testing.T, body []byte, sumsPath string) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(body)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/test.iso"):
			w.Write(body)
		case sumsPath != "" && r.URL.Path == sumsPath:
			w.Write([]byte(hex.EncodeToString(sum[:]) + "  test.iso\n"))
		default:
			http.NotFound(w, r)
		}
	}))
}

func waitForDownload(t *testing.T, filename string) *DownloadProgress {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := downloadMgr.Get(filename); p != nil && p.Status != "downloading" {
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("download did not finish")
	return nil
}

func TestDownloadPublishesImageOnlyAfterTransferFinishes(t *testing.T) {
	const (
		filename = "paused.iso"
		first    = "first half of ISO"
		last     = "second half of ISO"
	)
	resume := make(chan struct{})
	var resumeOnce sync.Once
	finish := func() { resumeOnce.Do(func() { close(resume) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(first))
		w.(http.Flusher).Flush()
		<-resume
		w.Write([]byte(last))
	}))
	defer srv.Close()
	h := &Handler{isoDir: t.TempDir()}
	dest := filepath.Join(h.isoDir, filename)
	sum := sha256.Sum256([]byte(first + last))
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.downloadISO(srv.URL, filename, dest, downloadOptions{SHA256: hex.EncodeToString(sum[:])})
	}()
	defer func() {
		finish()
		<-done
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if p := downloadMgr.Get(filename); p != nil && p.DownloadedBytes == int64(len(first)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("download never reached the paused state")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(dest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("final ISO path must be absent during download: stat returned %v", err)
	}
	if files, err := imagescan.Scan(h.isoDir); err != nil || len(files) != 0 {
		t.Fatalf("scan during download: files = %v, err = %v", files, err)
	}

	finish()
	<-done
	if p := waitForDownload(t, filename); p.Status != "completed" || p.Verification != "verified" {
		t.Fatalf("progress = %+v", p)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != first+last {
		t.Fatalf("final ISO contents = %q, err = %v", got, err)
	}
	if files, err := imagescan.Scan(h.isoDir); err != nil || len(files) != 1 || files[0].Filename != filename {
		t.Fatalf("scan after download: files = %v, err = %v", files, err)
	}
}

func TestDownloadRemovesFileOnChecksumMismatch(t *testing.T) {
	body := []byte("iso payload")
	srv := newDownloadTestServer(t, body, "")
	defer srv.Close()
	h := &Handler{isoDir: t.TempDir()}
	dest := filepath.Join(h.isoDir, "test.iso")
	downloadMgr.TryBegin(srv.URL+"/pub/test.iso", "test.iso")
	h.downloadISO(srv.URL+"/pub/test.iso", "test.iso", dest, downloadOptions{SHA256: strings.Repeat("0", 64)})
	p := waitForDownload(t, "test.iso")
	if p.Status != "error" || p.Verification != "mismatch" || !strings.Contains(p.Error, "mismatch") {
		t.Fatalf("progress = %+v", p)
	}
	if files, err := os.ReadDir(h.isoDir); err != nil || len(files) != 0 {
		t.Fatalf("mismatched download left files: %v, err = %v", files, err)
	}
}

func TestDownloadVerifiesAgainstDiscoveredChecksumFile(t *testing.T) {
	body := []byte("another iso payload")
	srv := newDownloadTestServer(t, body, "/pub/SHA256SUMS")
	defer srv.Close()
	h := &Handler{isoDir: t.TempDir()}
	dest := filepath.Join(h.isoDir, "test.iso")
	downloadMgr.TryBegin(srv.URL+"/pub/test.iso", "test.iso")
	h.downloadISO(srv.URL+"/pub/test.iso", "test.iso", dest, downloadOptions{CatalogueID: "demo"})
	p := waitForDownload(t, "test.iso")
	if p.Status != "completed" || p.Verification != "verified" {
		t.Fatalf("progress = %+v", p)
	}
	sum := sha256.Sum256(body)
	if p.Checksum != hex.EncodeToString(sum[:]) {
		t.Fatalf("checksum = %q", p.Checksum)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != string(body) {
		t.Fatalf("file content wrong: %v", err)
	}
}

func TestDownloadWithoutChecksumIsUnverified(t *testing.T) {
	srv := newDownloadTestServer(t, []byte("plain"), "")
	defer srv.Close()
	h := &Handler{isoDir: t.TempDir()}
	dest := filepath.Join(h.isoDir, "test.iso")
	downloadMgr.TryBegin(srv.URL+"/plain/test.iso", "test.iso")
	h.downloadISO(srv.URL+"/plain/test.iso", "test.iso", dest, downloadOptions{})
	p := waitForDownload(t, "test.iso")
	if p.Status != "completed" || p.Verification != "unverified" {
		t.Fatalf("progress = %+v", p)
	}
}

func TestClearFailedDownloadsKeepsActiveAndCompleted(t *testing.T) {
	manager := &DownloadManager{downloads: make(map[string]*DownloadProgress)}
	for _, filename := range []string{"failed.iso", "completed.iso", "retry.iso", "active.iso"} {
		manager.TryBegin("https://example.test/"+filename, filename)
	}
	manager.Error("failed.iso", "HTTP 404")
	manager.Error("retry.iso", "HTTP 404")
	manager.TryBegin("https://example.test/retry.iso", "retry.iso")
	manager.Complete("completed.iso")

	manager.ClearFailed()
	if got := manager.Get("failed.iso"); got != nil {
		t.Fatalf("failed download still present: %+v", got)
	}
	for filename, status := range map[string]string{
		"completed.iso": "completed", "retry.iso": "downloading", "active.iso": "downloading",
	} {
		if got := manager.Get(filename); got == nil || got.Status != status {
			t.Errorf("%s: got %+v, want status %s", filename, got, status)
		}
	}
}
