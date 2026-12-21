package server

import (
	"bootimus/internal/models"
	"bootimus/internal/proxydhcp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWizardLifecycle(t *testing.T) {
	e := newAccessEnv(t)
	const mac = "02:00:00:00:01:01"
	const url = "/api/clients/compatibility?mac=" + mac
	createClient(t, e, &models.Client{MACAddress: mac, Enabled: true, PXEProfile: "native"})
	if err := e.store.SetNextBootImage(mac, "keep.iso"); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.doJSON(http.MethodPost, url, e.viewer, map[string]string{"action": "start"}); code != 403 {
		t.Fatal(code)
	}
	action := func(name string) {
		t.Helper()
		code, body := e.doJSON(http.MethodPost, url, e.admin, map[string]string{"action": name})
		if code != 200 {
			t.Fatalf("%s: %d %s", name, code, body)
		}
	}
	s := e.server
	event := proxydhcp.Event{MAC: mac, ArchKnown: true, MessageType: "DISCOVER", Transaction: "one"}
	if s.wizard.offer(event, false) != "" {
		t.Fatal("unsolicited wizard")
	}
	action("start")
	w := s.wizard.sessions[mac]
	if s.wizard.offer(event, false) != "bios" {
		t.Fatal("wrong start")
	}
	w.last = time.Now().Add(-time.Minute)
	if s.wizard.offer(event, false) != "bios" {
		t.Fatal("duplicate advanced")
	}
	event.Transaction = "two"
	if s.wizard.offer(event, true) != "" || w.Attempt != 1 {
		t.Fatal("chain advanced")
	}
	if s.wizard.offer(event, false) != "native" {
		t.Fatal("no fallback")
	}
	action("pause")
	if s.wizard.offer(event, false) != "" {
		t.Fatal("paused")
	}
	action("resume")
	w.last = time.Now().Add(-time.Minute)
	event.Transaction = "three"
	if s.wizard.offer(event, false) != "native" {
		t.Fatal("resume advanced")
	}
	action("retry")
	if s.wizard.offer(event, false) != "native" {
		t.Fatal("retry advanced")
	}
	action("cancel")
	if s.wizard.offer(event, false) != "" {
		t.Fatal("cancel failed")
	}
	action("start")
	event.Arch = 6
	if s.wizard.offer(event, false) != "ia32" {
		t.Fatal("wrong UEFI")
	}
	if s.renderBootMenu(mac, "127.0.0.1:123", false).Kind == "compatibility" {
		t.Fatal("preview triggered wizard")
	}
	test := s.renderBootMenu(mac, "127.0.0.1:123", true)
	if test.Kind != "compatibility" || strings.Contains(test.Script, "keep.iso") || strings.Contains(test.Script, "goto iso") {
		t.Fatal(test.Script)
	}
	w = s.wizard.sessions[mac]
	confirm := func(token string) int {
		res := httptest.NewRecorder()
		s.confirmWizard(res, httptest.NewRequest("GET", "/wizard-confirm.ipxe?mac="+mac+"&token="+token, nil))
		return res.Code
	}
	token := w.token
	if token == "" || confirm("wrong") != 404 || confirm(token) != 200 || confirm(token) != 404 {
		t.Fatal("confirmation failed")
	}
	c, err := e.store.GetClient(mac)
	if err != nil || c.PXEProfile != "ia32" || c.NextBootImage != "keep.iso" || c.PXEPrevious == nil || *c.PXEPrevious != "native" {
		t.Fatal("winner or queued boot incorrect")
	}
	s.wizard.sessions = nil
	action("restore")
	c, _ = e.store.GetClient(mac)
	if c.PXEProfile != "native" || c.PXEPrevious != nil {
		t.Fatal("restore failed")
	}
	action("start")
	s.wizard.sessions[mac].Expires = time.Now().Unix() - 1
	if s.wizard.offer(event, false) != "" || s.wizardMenu(mac) != "" {
		t.Fatal("expired test")
	}
}

func TestWizardAttemptBoundaries(t *testing.T) {
	const mac = "02:00:00:00:01:02"
	w := &wizardSession{State: "running", Expires: time.Now().Add(time.Minute).Unix()}
	reg := wizardRegistry{sessions: map[string]*wizardSession{mac: w}}
	ev := proxydhcp.Event{MAC: mac, MessageType: "DISCOVER", Arch: 7, ArchKnown: true}
	for i, want := range []string{"modern", "snp", "snp-all", "efi-classic", "efi-minimal", ""} {
		ev.Transaction = string(rune('A' + i))
		w.last = time.Now().Add(-time.Minute)
		if got := reg.offer(ev, false); got != want {
			t.Fatalf("step %d: %q, want %q", i, got, want)
		}
		if i == 0 {
			ev.Transaction = "immediate"
			if got := reg.offer(ev, false); got != want {
				t.Fatal("rapid retry advanced")
			}
			ev.MessageType = "REQUEST"
			w.last = time.Now().Add(-time.Minute)
			if got := reg.offer(ev, false); got != want {
				t.Fatal("DHCP request advanced")
			}
			ev.MessageType = "DISCOVER"
		}
	}
	if w.State != "exhausted" {
		t.Fatal(w.State)
	}
	w.State = "running"
	ev.Arch = 6
	if got := reg.offer(ev, false); got != "ia32" {
		t.Fatal("did not switch architecture")
	}
	ev.ArchKnown = false
	if reg.offer(ev, false) != "" || w.Attempt != 0 {
		t.Fatal("guessed architecture")
	}
}
