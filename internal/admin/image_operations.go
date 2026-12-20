package admin

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"bootimus/internal/extractor"
	"bootimus/internal/imagescan"
	"bootimus/internal/models"

	"gorm.io/gorm"
)

var (
	errImageOperationActive = errors.New("another operation is already running for this image")
	errImageDownloading     = errors.New("wait for the image download to complete")
)

type imageOperationProgress struct {
	extractor.ProgressSnapshot
	Status string `json:"status"`
	Error  string `json:"error"`
}

func (s *extractionState) snapshot() imageOperationProgress {
	progress := s.reporter.Snapshot()
	if s.status == "done" {
		progress.Percent = 100
	}
	return imageOperationProgress{ProgressSnapshot: progress, Status: s.status, Error: s.errMsg}
}

func (h *Handler) runImageOperation(filename, stage string, run func(*extractor.ProgressReporter) error) error {
	return h.executeImageOperation(filename, stage, false, run)
}

// Reserve the image and publish progress before acknowledging a background job.
func (h *Handler) executeImageOperation(filename, stage string, background bool, run func(*extractor.ProgressReporter) error) error {
	return h.scheduleImageOperation(filename, stage, background, nil, run)
}

func (h *Handler) scheduleImageOperation(filename, stage string, background bool, prepare func() bool, run func(*extractor.ProgressReporter) error) error {
	mu := h.bootWimLock(filename)
	if !mu.TryLock() {
		return errImageOperationActive
	}

	if download := downloadMgr.Get(filename); download != nil && download.Status == "downloading" {
		mu.Unlock()
		return errImageDownloading
	}

	if prepare != nil && !prepare() {
		mu.Unlock()
		return errImageOperationActive
	}
	reporter := extractor.NewProgressReporter()
	reporter.SetStage("Queued · " + stage)
	state := &extractionState{reporter: reporter, status: "queued"}
	h.extractionMu.Lock()
	if h.extractionStates == nil {
		h.extractionStates = make(map[string]*extractionState)
	}
	h.extractionStates[filename] = state
	h.extractionMu.Unlock()

	done := make(chan error, 1)
	h.imageQueue.submit(1, func() {
		h.extractionMu.Lock()
		state.status = "running"
		reporter.SetStage(stage)
		h.extractionMu.Unlock()
		err := runSafely(func() error { return run(reporter) })
		h.extractionMu.Lock()
		if err != nil {
			state.status, state.errMsg = "error", err.Error()
		} else {
			reporter.SetStage("Complete")
			state.status = "done"
		}
		h.extractionMu.Unlock()

		time.AfterFunc(30*time.Second, func() {
			h.extractionMu.Lock()
			if h.extractionStates[filename] == state {
				delete(h.extractionStates, filename)
			}
			h.extractionMu.Unlock()
		})
		mu.Unlock()
		done <- err
	})
	if background {
		return nil
	}
	return <-done
}

func (h *Handler) sendImageOperationError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, errImageOperationActive) || errors.Is(err, errImageDownloading) {
		status = http.StatusConflict
	}
	h.sendJSON(w, status, Response{Success: false, Error: err.Error()})
}

func (h *Handler) ImageJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.sendJSON(w, http.StatusMethodNotAllowed, Response{Success: false, Error: "Method not allowed"})
		return
	}
	h.extractionMu.RLock()
	operations := make(map[string]imageOperationProgress, len(h.extractionStates))
	for filename, state := range h.extractionStates {
		snapshot := state.snapshot()
		if snapshot.Status == "running" && h.verifier != nil {
			if v := h.verifier.Get(filename); v != nil && v.Status == "running" {
				snapshot.Percent = v.Percent
			}
		}
		operations[filename] = snapshot
	}
	h.extractionMu.RUnlock()
	h.sendJSON(w, http.StatusOK, Response{Success: true, Data: map[string]any{
		"operations": operations,
		"downloads":  downloadMgr.GetAll(),
	}})
}

func (h *Handler) ApplyRecommendedSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.sendJSON(w, http.StatusMethodNotAllowed, Response{Success: false, Error: "Method not allowed"})
		return
	}
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		h.sendJSON(w, http.StatusBadRequest, Response{Success: false, Error: "Missing filename parameter"})
		return
	}
	image, err := h.storage.GetImage(filename)
	if err != nil {
		h.sendJSON(w, http.StatusNotFound, Response{Success: false, Error: "Image not found"})
		return
	}
	method, err := h.recommendedBootMethod(image)
	if err != nil {
		h.sendJSON(w, http.StatusBadRequest, Response{Success: false, Error: err.Error()})
		return
	}
	if !h.imageRequest(w, r, filename, "Applying recommended boot settings...", func(reporter *extractor.ProgressReporter) error {
		return h.applyRecommendedSettings(image, method, reporter)
	}) {
		return
	}
	h.sendJSON(w, http.StatusOK, Response{Success: true, Message: fmt.Sprintf("Recommended settings applied (%s)", method), Data: image})
}

func (h *Handler) recommendedBootMethod(image *models.Image) (string, error) {
	if image.BootMethod == imagescan.BootMethodUKI {
		return imagescan.BootMethodUKI, nil
	}
	var profile *models.DistroProfile
	if image.Distro != "" {
		var err error
		profile, err = h.storage.GetDistroProfile(image.Distro)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", err
		}
	} else if h.profileManager != nil {
		profile, _ = h.profileManager.MatchProfile(image.Filename)
	}
	compatible, hint := checkSanbootCompatibility(image.Distro, image.Filename)
	method := "kernel"
	if profile != nil && profile.BootMethod != "" {
		method = profile.BootMethod
	} else if compatible {
		method = "sanboot"
	}
	switch method {
	case "sanboot":
		if !compatible {
			return "", fmt.Errorf("SAN boot is not recommended for this image: %s", hint)
		}
	case "kernel", "wimboot":
		method = "kernel"
	case "nbd":
		if !h.NBDEnabled {
			return "", errors.New("the recommended boot method requires the NBD server")
		}
	case "nfs":
		if !h.NFSEnabled {
			return "", errors.New("the recommended boot method requires the NFS server")
		}
	default:
		return "", fmt.Errorf("unsupported recommended boot method %q", method)
	}
	return method, nil
}

func (h *Handler) applyRecommendedSettings(image *models.Image, method string, reporter *extractor.ProgressReporter) error {
	if method == imagescan.BootMethodUKI {
		return nil
	}
	filename := image.Filename
	if method == "kernel" || method == "nfs" {
		extractedNow := !image.Extracted || image.ExtractionError != ""
		if info, err := os.Stat(filepath.Join(h.isoDir, filename)); err == nil && image.ExtractedAt != nil {
			extractedNow = extractedNow || info.ModTime().After(*image.ExtractedAt)
		}
		if extractedNow {
			if _, err := h.extractImageFilesLocked(filename, image, reporter); err != nil {
				return err
			}
		}
		if image.NetbootRequired && !image.NetbootAvailable {
			reporter.SetStage("Downloading netboot files...")
			if _, err := h.downloadNetbootFiles(filename, image); err != nil {
				return err
			}
			image.NetbootAvailable = true
		}
		if (image.Distro == models.DistroWindows || image.Distro == models.DistroWindows7) && h.smbRequested {
			fingerprint := h.computeSMBPatchFingerprint(image)
			if !image.SMBInstallEnabled || image.SMBPatchFingerprint != fingerprint {
				reporter.SetStage("Patching Windows boot.wim for SMB...")
				// The extraction path has already attempted the patch for fresh media.
				if extractedNow || !h.patchWindowsBootWim(filename) {
					return errors.New("Windows boot.wim could not be patched. Check the SMB server and wimlib, or re-extract the ISO if its boot files are incomplete")
				}
				image.SMBInstallEnabled = true
				image.SMBPatchFingerprint = fingerprint
			}
		}
	} else if method == "sanboot" {
		image.SanbootCompatible = true
		image.SanbootHint = ""
	}
	image.BootMethod = method
	return h.storage.UpdateImage(filename, image)
}
