package server

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"bootimus/internal/proxydhcp"
)

const (
	pxeAttemptLimit = 256
	pxeStageLimit   = 20
	pxeMatchWindow  = 2 * time.Minute
)

const (
	pxeDHCP = iota + 1
	pxeLoader
	pxeInventory
	pxeMenu
	pxeSelection
)

type pxeStage struct {
	Arch   *int      `json:"arch,omitempty"`
	Time   time.Time `json:"time"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Status string    `json:"status"`
	order  int
}

type pxeAttempt struct {
	ID     uint64     `json:"id"`
	MAC    string     `json:"-"`
	Start  time.Time  `json:"start"`
	Last   pxeStage   `json:"last"`
	Stages []pxeStage `json:"stages"`
	ip     string
	xid    string
	seen   time.Time
}

type pendingLoader struct {
	ip    string
	stage pxeStage
}

// pxeAttempts keeps a bounded recent history, like the proxyDHCP debug log.
type pxeAttempts struct {
	mu      sync.Mutex
	nextID  uint64
	items   []pxeAttempt
	loaders []pendingLoader
}

func pxeSourceIP(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.IsUnspecified() {
		return ""
	}
	return ip.Unmap().String()
}

func (r *pxeAttempts) latest(mac string, now time.Time) *pxeAttempt {
	for i := len(r.items) - 1; i >= 0; i-- {
		a := &r.items[i]
		if a.MAC == mac && now.Sub(a.seen) <= pxeMatchWindow {
			return a
		}
	}
	return nil
}

func (r *pxeAttempts) start(mac string, now time.Time) *pxeAttempt {
	r.nextID++
	for i := len(r.items) - 1; i >= 0; i-- {
		if r.items[i].MAC == mac {
			r.items[i].ip = ""
			break
		}
	}
	if len(r.items) == pxeAttemptLimit {
		copy(r.items, r.items[1:])
		r.items = r.items[:pxeAttemptLimit-1]
	}
	r.items = append(r.items, pxeAttempt{MAC: mac, ID: r.nextID, Start: now})
	return &r.items[len(r.items)-1]
}

func (a *pxeAttempt) add(stage pxeStage) {
	if stage.Time.After(a.seen) {
		a.seen = stage.Time
	}
	if n := len(a.Stages); n > 0 {
		last := a.Stages[n-1]
		if last.Title == stage.Title && last.Detail == stage.Detail && last.Status == stage.Status && (last.Arch == stage.Arch || (last.Arch != nil && stage.Arch != nil && *last.Arch == *stage.Arch)) {
			return
		}
	}
	if len(a.Stages) < pxeStageLimit {
		a.Stages = append(a.Stages, stage)
	} else {
		// Keep the first observation even if this client retries many times.
		copy(a.Stages[1:], a.Stages[2:])
		a.Stages[len(a.Stages)-1] = stage
	}
	if stage.order > a.Last.order || (stage.order == a.Last.order && stage.Time.After(a.Last.Time)) {
		a.Last = stage
	}
}

func (r *pxeAttempts) observeDHCP(event proxydhcp.Event) {
	mac, valid := bootMAC(event.MAC)
	if !valid || mac == "unknown" || (!strings.HasPrefix(event.VendorClass, "PXEClient") && !strings.HasPrefix(event.VendorClass, "HTTPClient")) {
		return
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.latest(mac, now)
	if a == nil || (strings.EqualFold(event.MessageType, "DISCOVER") && event.Transaction != a.xid && a.Last.order >= pxeInventory) {
		a = r.start(mac, now)
	}
	a.xid = event.Transaction
	if ip := pxeSourceIP(event.ClientIP); ip != "" {
		a.ip = ip
	}
	title, status := "DHCP request observed", timelineStatusInfo
	switch event.Outcome {
	case proxydhcp.OutcomeReplied:
		title, status = "DHCP boot information sent", timelineStatusOK
	case proxydhcp.OutcomeFailed:
		title, status = "DHCP reply failed", timelineStatusFailed
	}
	var arch *int
	if event.ArchKnown {
		arch = &event.Arch
	}
	a.add(pxeStage{Arch: arch, Time: now, Title: title, Detail: event.Decision, Status: status, order: pxeDHCP})
}

func (r *pxeAttempts) uniqueIP(ip string, now time.Time) (match *pxeAttempt, ambiguous bool) {
	for i := len(r.items) - 1; i >= 0; i-- {
		a := &r.items[i]
		if ip != a.ip || now.Sub(a.seen) > pxeMatchWindow {
			continue
		}
		if match != nil {
			return nil, true
		}
		match = a
	}
	return match, false
}

func (r *pxeAttempts) observeLoader(remote, filename, protocol string, success bool) {
	ext := strings.ToLower(path.Ext(filename))
	if ext != ".efi" && ext != ".kpxe" && ext != ".pxe" && ext != ".kkpxe" && path.Base(filename) != "autoexec.ipxe" {
		return
	}
	ip := pxeSourceIP(remote)
	if ip == "" {
		return
	}
	now := time.Now()
	stage := pxeStage{Time: now, Title: "Bootloader transferred", Status: timelineStatusOK, order: pxeLoader,
		Detail: protocol + " " + filename + " from " + ip + " (matched by client IP)"}
	if protocol == "HTTP request" {
		stage.Title = "Bootloader requested"
		stage.Status = timelineStatusInfo
	} else if !success {
		stage.Title, stage.Status = "Bootloader transfer failed", timelineStatusFailed
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A later address change cannot disambiguate a shared IP at transfer time.
	a, ambiguous := r.uniqueIP(ip, now)
	if ambiguous {
		return
	}
	if a != nil && a.Last.order < pxeMenu {
		a.add(stage)
		return
	}
	if len(r.loaders) == pxeAttemptLimit {
		copy(r.loaders, r.loaders[1:])
		r.loaders = r.loaders[:pxeAttemptLimit-1]
	}
	r.loaders = append(r.loaders, pendingLoader{ip, stage})
}

func (r *pxeAttempts) observeClient(mac, remote string, stage pxeStage) {
	mac, valid := bootMAC(mac)
	if !valid || mac == "unknown" {
		return
	}
	now := time.Now()
	ip := pxeSourceIP(remote)
	stage.Time = now
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.latest(mac, now)
	if a == nil || (stage.order == pxeInventory && a.Last.order >= pxeMenu) {
		a = r.start(mac, now)
	}
	if ip != "" {
		a.ip = ip
		a.seen = now
		// A loader transfer seen before the MAC was known can be linked to the
		// first client callback if no other recent attempt claims that IP.
		_, ambiguous := r.uniqueIP(ip, now)
		earliest := a.Start.Add(-30 * time.Second)
		retained := r.loaders[:0]
		for _, pending := range r.loaders {
			if now.Sub(pending.stage.Time) > pxeMatchWindow {
				continue
			}
			if pending.ip != ip {
				retained = append(retained, pending)
			} else if !ambiguous && !pending.stage.Time.Before(earliest) {
				a.add(pending.stage)
				if pending.stage.Time.Before(a.Start) {
					a.Start = pending.stage.Time
				}
			}
		}
		r.loaders = retained
	}
	a.add(stage)
}

func (r *pxeAttempts) forClient(mac string) []pxeAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempts := []pxeAttempt{}
	for i := len(r.items) - 1; i >= 0; i-- {
		a := r.items[i]
		if a.MAC != mac {
			continue
		}
		a.Stages = append([]pxeStage(nil), a.Stages...)
		sort.SliceStable(a.Stages, func(i, j int) bool { return a.Stages[i].Time.Before(a.Stages[j].Time) })
		attempts = append(attempts, a)
	}
	return attempts
}

func (s *Server) recordPXEMenu(mac, remote string, rendered bootMenuRender) {
	stage := pxeStage{Title: "Boot menu served", Status: timelineStatusOK, order: pxeMenu}
	switch rendered.Kind {
	case "compatibility":
		stage.Title = "Compatibility test menu sent"
	case "locked":
		stage.Title = "Password menu served"
	case "install":
		stage.Title = "Cluster installer script served"
	case "unavailable":
		stage.Title, stage.Status = "Boot menu unavailable", timelineStatusFailed
	default:
		menu := describeMenu(rendered.Script, rendered.appearance)
		count := 0
		for _, screen := range menu.Screens {
			for _, item := range screen.Items {
				if strings.HasPrefix(item.ID, "iso") {
					count++
				}
			}
		}
		stage.Detail = fmt.Sprintf("%d installer entries", count)
		if count == 0 {
			stage.Title, stage.Status = "Boot menu has no installers", timelineStatusInfo
		}
		if menu.Automatic == "diskimaging" && rendered.DiskJob != "" {
			stage.Detail += " · automatic boot: " + rendered.DiskJob
		} else if menu.Automatic != "" && rendered.NextBootImage != "" {
			stage.Detail += " · automatic boot: " + rendered.NextBootImage
		} else if menu.Automatic != "" {
			stage.Detail += " · automatic boot: " + menu.Automatic
		}
	}
	if rendered.NextBootBlocked != "" {
		stage.Detail += " · Next boot blocked: " + rendered.NextBootBlocked
	}
	s.pxeAttempts.observeClient(mac, remote, stage)
}

func (s *Server) handlePXEAttempts(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mac, valid := bootMAC(req.URL.Query().Get("mac"))
	if !valid || mac == "unknown" {
		http.Error(w, "A valid client MAC is required", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "data": s.pxeAttempts.forClient(mac)})
}
