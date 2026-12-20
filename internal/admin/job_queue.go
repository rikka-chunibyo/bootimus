package admin

import (
	"fmt"
	"log"
	"net/http"
	"sync"

	"bootimus/internal/extractor"
)

// Start workers on demand. Idle handlers retain no goroutines.
type jobQueue struct {
	mu      sync.Mutex
	workers int
	waiting []func()
}

func (q *jobQueue) submit(limit int, job func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.workers >= limit {
		q.waiting = append(q.waiting, job)
		return
	}
	q.workers++
	go func() {
		for {
			job()
			q.mu.Lock()
			if len(q.waiting) == 0 {
				q.workers--
				q.mu.Unlock()
				return
			}
			job, q.waiting[0] = q.waiting[0], nil
			q.waiting = q.waiting[1:]
			q.mu.Unlock()
		}
	}()
}

func runSafely(run func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("Image operation panic: %v", v)
			err = fmt.Errorf("image operation failed unexpectedly; check server logs")
		}
	}()
	return run()
}

// Existing clients can still request the final result inline.
func (h *Handler) imageRequest(w http.ResponseWriter, r *http.Request, filename, stage string, run func(*extractor.ProgressReporter) error) bool {
	background := r.Header.Get("Prefer") == "respond-async"
	if err := h.executeImageOperation(filename, stage, background, run); err != nil {
		h.sendImageOperationError(w, err)
		return false
	}
	if !background {
		return true
	}
	w.Header().Set("Preference-Applied", "respond-async")
	h.sendJSON(w, http.StatusAccepted, Response{Success: true, Message: "Image operation accepted"})
	return false
}
