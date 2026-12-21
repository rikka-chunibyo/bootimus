package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"bootimus/internal/proxydhcp"
)

func TestPXEAttemptCorrelatesLoaderAndClientStages(t *testing.T) {
	env := newAccessEnv(t)
	const mac = "02:00:00:00:10:01"
	const address = "192.0.2.25:12345"
	event := proxydhcp.Event{
		MAC: mac, ArchKnown: true, Arch: 6, VendorClass: "PXEClient", MessageType: "DISCOVER", Transaction: "1234",
		Decision: "Sent OFFER for bootimus.efi", Outcome: proxydhcp.OutcomeReplied,
	}
	env.server.pxeAttempts.observeDHCP(event)
	env.server.pxeAttempts.observeLoader(address, "bootimus.efi", "TFTP", true)

	menu := httptest.NewRequest(http.MethodGet, "/menu.ipxe?mac="+mac, nil)
	menu.RemoteAddr = address
	env.server.handleIPXEMenu(httptest.NewRecorder(), menu)
	selected := httptest.NewRequest(http.MethodGet, "/boot-event?mac="+mac+"&local=1", nil)
	selected.RemoteAddr = address
	env.server.handleBootEvent(httptest.NewRecorder(), selected)

	code, body := env.do(http.MethodGet, "/api/clients/pxe-attempts?mac="+mac, env.viewer)
	var response struct{ Data []pxeAttempt }
	if err := json.Unmarshal([]byte(body), &response); code != http.StatusOK || err != nil {
		t.Fatalf("unexpected attempt response: %d %s, %v", code, body, err)
	}
	if len(response.Data) != 1 || response.Data[0].Last.Title != "Local disk selected" {
		t.Fatalf("unexpected attempts: %+v", response.Data)
	}
	stages := response.Data[0].Stages
	if len(stages) != 4 || stages[0].Arch == nil || *stages[0].Arch != 6 || stages[0].Title != "DHCP boot information sent" ||
		stages[1].Title != "Bootloader transferred" || !strings.Contains(stages[1].Detail, "matched by client IP") ||
		stages[2].Title != "Boot menu has no installers" {
		t.Fatalf("unexpected stages: %+v", stages)
	}

	env.server.pxeAttempts.observeDHCP(event)
	event.Transaction = "5678"
	env.server.pxeAttempts.observeDHCP(event)
	if attempts := env.server.pxeAttempts.forClient(mac); len(attempts) != 2 || len(attempts[0].Stages) != 1 {
		t.Fatalf("expected a new attempt for a new discovery after the menu, got %+v", attempts)
	}
	page, err := env.server.clientTimeline(mac, timelineCursor{}, 50, false)
	if err != nil || len(page.Items) != 2 || page.Items[0].Kind != timelineKindPXE || len(page.Items[1].Stages) != 5 {
		t.Fatalf("unexpected client timeline: %+v, %v", page, err)
	}
}

func TestPXEAttemptKeepsAmbiguousLoaderUnassigned(t *testing.T) {
	var recorder pxeAttempts
	for _, mac := range []string{"02:00:00:00:10:01", "02:00:00:00:10:02"} {
		recorder.observeDHCP(proxydhcp.Event{
			MAC: mac, VendorClass: "PXEClient", ClientIP: "192.0.2.25",
			Outcome: proxydhcp.OutcomeReplied,
		})
	}
	recorder.observeLoader("192.0.2.25:55", "undionly.kpxe", "TFTP", false)
	const mac = "02:00:00:00:10:02"
	recorder.observeClient(mac, "192.0.2.25:56", pxeStage{Title: "Menu", order: pxeMenu})
	attempts := recorder.forClient(mac)
	if len(attempts) != 1 || len(attempts[0].Stages) != 2 {
		t.Fatalf("ambiguous loader must not be attributed: %+v", attempts)
	}
}

func TestPXEAttemptDoesNotReassignAmbiguousLoaderAfterIPChange(t *testing.T) {
	var recorder pxeAttempts
	const first, second = "02:00:00:00:10:01", "02:00:00:00:10:02"
	for _, mac := range []string{first, second} {
		recorder.observeDHCP(proxydhcp.Event{MAC: mac, VendorClass: "PXEClient", ClientIP: "192.0.2.25"})
	}
	recorder.observeLoader("192.0.2.25:55", "undionly.kpxe", "TFTP", true)
	recorder.observeClient(first, "192.0.2.26:56", pxeStage{Title: "Inventory", order: pxeInventory})
	recorder.observeClient(second, "192.0.2.25:56", pxeStage{Title: "Menu", order: pxeMenu})
	if stages := recorder.forClient(second)[0].Stages; len(stages) != 2 {
		t.Fatalf("IP change cannot resolve a previously ambiguous transfer: %+v", stages)
	}
}
