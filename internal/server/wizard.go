package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"bootimus/internal/proxydhcp"
	"gorm.io/gorm"
)

type wizardRegistry struct {
	sync.Mutex
	sessions map[string]*wizardSession
}
type wizardSession struct {
	State           string   `json:"state"`
	Stage           string   `json:"stage"`
	Plan            []string `json:"plan,omitempty"`
	Attempt         int      `json:"attempt"`
	Expires         int64    `json:"expires,omitempty"`
	original, token string
	awaiting        bool
}

func (w *wizardSession) active() bool {
	return w != nil && (w.State == "running" || w.State == "paused")
}
func (r *wizardRegistry) current(mac string) *wizardSession {
	w := r.sessions[mac]
	if w != nil && time.Now().Unix() >= w.Expires {
		delete(r.sessions, mac)
		return nil
	}
	return w
}

func wizardPlan(e proxydhcp.Event) []string {
	if !e.ArchKnown {
		return nil
	}
	switch e.Arch {
	case 0:
		return []string{"bios", "native", "vintage", "maximum", "minimal"}
	case 6:
		return []string{"ia32", "ia32-classic"}
	case 7, 9:
		return []string{"modern", "snp", "snp-all", "efi-classic", "efi-minimal"}
	case 15:
		return []string{"ia32"}
	case 16, 17:
		return []string{"modern", "snp", "snp-all"}
	}
	return nil
}

func (r *wizardRegistry) offer(e proxydhcp.Event, ipxe bool) string {
	r.Lock()
	defer r.Unlock()
	w := r.current(e.MAC)
	if !w.active() || w.State != "running" {
		return ""
	}
	// A NIC with iPXE in ROM needs no firmware loader. Do not record
	// an untested override, or count a second DHCP exchange as a reboot.
	if ipxe {
		if w.Attempt == 0 || w.Plan[0] == "direct" {
			w.awaiting = false
			w.Plan = []string{"direct"}
			w.Attempt = 1
			w.Stage = "Built-in iPXE detected"
		}
		return ""
	}
	plan := wizardPlan(e)
	if len(plan) == 0 {
		w.Plan = nil
		w.token = ""
		w.Attempt = 0
		w.Stage = "Waiting for a supported x86 firmware architecture"
		return ""
	}
	if strings.HasPrefix(e.VendorClass, "HTTPClient") && len(plan) > 3 {
		plan = plan[:3]
	}
	// DHCP retries can use a fresh transaction ID. Only the operator
	// can tell when a loader has stalled and a different one is needed.
	if !slices.Equal(w.Plan, plan) {
		w.Plan = plan
		w.Attempt = 1
		w.token = ""
	}
	w.awaiting = false
	w.Stage = "Firmware requested a loader"
	return w.Plan[w.Attempt-1]
}

func (s *Server) handleWizard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "error": msg})
	}
	mac, ok := bootMAC(r.URL.Query().Get("mac"))
	if !ok || mac == "unknown" {
		fail(400, "Enter a wired MAC address.")
		return
	}
	var cmd struct {
		Action string `json:"action"`
	}
	if r.Method == http.MethodPost {
		if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Action == "" {
			fail(400, "Choose a wizard action.")
			return
		}
	} else if r.Method != http.MethodGet {
		fail(405, "Use GET or POST.")
		return
	}
	client, err := s.config.Storage.GetClient(mac)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		fail(500, "Cannot load client.")
		return
	}
	reg := &s.wizard
	reg.Lock()
	defer reg.Unlock()
	session := reg.current(mac)
	profile := ""
	if client != nil {
		profile = client.PXEProfile
	}
	canRestore := client != nil && client.PXEPrevious != nil
	switch cmd.Action {
	case "":
	case "start":
		if session.active() {
			fail(409, "A test is already active.")
			return
		}
		if client != nil && client.PXETrialUntil > time.Now().Unix() {
			fail(409, "Clear the one-time profile or let it expire first.")
			return
		}
		if reg.sessions == nil {
			reg.sessions = make(map[string]*wizardSession)
		}
		for key := range reg.sessions {
			reg.current(key)
		}
		session = &wizardSession{State: "running", Stage: "Waiting for firmware PXE", Expires: time.Now().Add(30 * time.Minute).Unix(), original: profile}
		reg.sessions[mac] = session
	case "restore":
		if session.active() || !canRestore {
			fail(409, "No restorable profile or test still active.")
			return
		}
		previous := *client.PXEPrevious
		if saved, err := s.config.Storage.SaveWizardProfile(mac, profile, previous, true); err != nil || !saved {
			fail(409, "Could not restore the profile. Refresh and try again.")
			return
		}
		delete(reg.sessions, mac)
		session = nil
		profile = previous
		canRestore = false
	case "cancel":
		delete(reg.sessions, mac)
		session = nil
	case "pause", "resume", "retry", "next", "previous":
		if !session.active() {
			fail(409, "This session has ended.")
			return
		}
		switch cmd.Action {
		case "previous", "next":
			step := session.Attempt + 1
			if cmd.Action == "previous" {
				step = session.Attempt - 1
			}
			if session.State != "running" || step < 1 || step > len(session.Plan) {
				fail(409, "No such profile in the current test.")
				return
			}
			session.Attempt = step
			session.Stage = "Waiting for firmware PXE"
		case "pause":
			session.State = "paused"
			session.Stage = "Paused. Test menu only."
		case "resume":
			session.State = "running"
			session.Stage = "Waiting for firmware PXE"
		case "retry":
			session.State = "running"
			session.Stage = "Waiting to repeat this profile"
		}
		session.token = ""
		session.awaiting = true
	default:
		fail(400, "Unknown action.")
		return
	}
	if session == nil {
		session = &wizardSession{State: "idle"}
	}
	var stages []pxeStage
	if session.active() {
		attempts := s.pxeAttempts.forClient(mac)
		if len(attempts) > 0 {
			for _, stage := range attempts[0].Stages {
				if stage.Time.Unix() >= session.Expires-1800 {
					stages = append(stages, stage)
				}
			}
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"stages": stages, "success": true, "data": session, "profile": profile, "restore": canRestore, "proxy": s.proxyDHCPServer != nil})
}

func (s *Server) wizardMenu(mac string) string {
	s.wizard.Lock()
	defer s.wizard.Unlock()
	w := s.wizard.current(mac)
	if !w.active() {
		return ""
	}
	if w.State != "running" || w.Attempt == 0 || w.awaiting {
		return "#!ipxe\nset localboot 1\necho Bootimus compatibility test - no installer will start. Check the admin panel.\nprompt Press any key to return to firmware\nexit\n"
	}
	var token [16]byte
	rand.Read(token[:])
	w.token = hex.EncodeToString(token[:])
	w.Stage = "Test menu sent. Press Enter on the test PC to confirm"
	return fmt.Sprintf(`#!ipxe
set localboot 1
menu Bootimus compatibility test - %s
item confirm Confirm display and keyboard
item stop Return to firmware without saving
choose --default confirm answer || exit
iseq ${answer} confirm || exit
chain http://%s:%d/wizard-confirm.ipxe?mac=%s&token=%s || goto failed
exit
:failed
echo Confirmation failed. Check the admin panel.
prompt Press any key
exit
`, w.Plan[w.Attempt-1], s.config.ServerAddr, s.config.HTTPPort, mac, w.token)
}

func (s *Server) confirmWizard(out http.ResponseWriter, r *http.Request) {
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("Content-Type", "text/plain")
	mac, _ := bootMAC(r.URL.Query().Get("mac"))
	s.wizard.Lock()
	defer s.wizard.Unlock()
	w := s.wizard.current(mac)
	if r.Method != "GET" || w == nil || w.State != "running" || w.token == "" || w.token != r.URL.Query().Get("token") {
		http.NotFound(out, r)
		return
	}
	w.token = ""
	profile := w.Plan[w.Attempt-1]
	if profile == "direct" {
		w.State = "success"
		w.Stage = "Built-in iPXE confirmed the menu. No loader override needed."
		fmt.Fprint(out, "#!ipxe\nmenu Bootimus - built-in iPXE confirmed\nitem stop Test complete - return to firmware\nchoose selected || exit\nexit\n")
		return
	}
	saved, err := s.config.Storage.SaveWizardProfile(mac, w.original, profile, false)
	if err != nil || !saved {
		w.State = "paused"
		w.Stage = "Menu reached but profile could not be saved. Check registration and profile changes."
		http.Error(out, w.Stage, 409)
		return
	}
	w.State = "success"
	w.Stage = "iPXE confirmed the menu. Profile saved."
	fmt.Fprintf(out, "#!ipxe\nmenu Bootimus - %s saved\nitem stop Test complete - return to firmware\nchoose selected || exit\nexit\n", profile)
}
