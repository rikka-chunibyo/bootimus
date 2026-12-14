package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"bootimus/internal/models"
)

func TestIneligibleNextBootStaysQueuedAndUsesLocalDefault(t *testing.T) {
	env := newAccessEnv(t)
	client := &models.Client{MACAddress: "02:00:00:00:33:01", Enabled: true, Static: true}
	if err := env.store.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	client.ShowPublicImages = false
	if err := env.store.UpdateClient(client.MACAddress, client); err != nil {
		t.Fatal(err)
	}
	image := &models.Image{Name: "Hidden", Filename: "hidden.iso", Enabled: true, Public: true}
	if err := env.store.CreateImage(image); err != nil {
		t.Fatal(err)
	}

	request := map[string]string{"mac_address": client.MACAddress, "image_filename": image.Filename}
	if status, body := env.doJSON(http.MethodPost, "/api/clients/next-boot", env.admin, request); status != http.StatusBadRequest || !strings.Contains(body, "hidden") {
		t.Fatalf("ineligible queue returned %d %s", status, body)
	}
	// Existing actions can become ineligible when a client's policy changes.
	if err := env.store.SetNextBootImage(client.MACAddress, image.Filename); err != nil {
		t.Fatal(err)
	}
	preview := previewResponse(t, env, "/api/clients/menu-preview?mac="+client.MACAddress)
	if preview.NextBootBlocked == "" || preview.NextBootImage != "" {
		t.Fatalf("preview did not explain the blocked action: %+v", preview)
	}
	menu := env.server.renderBootMenu(client.MACAddress, "", true)
	if !strings.Contains(menu.Script, "choose --default local") {
		t.Fatalf("boot should fall back to local disk: %s", menu.Script)
	}
	stored, err := env.store.GetClient(client.MACAddress)
	if err != nil || stored.NextBootImage != image.Filename {
		t.Fatalf("blocked action was consumed: %+v %v", stored, err)
	}
	stored.ShowPublicImages = true
	if err := env.store.UpdateClient(stored.MACAddress, stored); err != nil {
		t.Fatal(err)
	}
	menu = env.server.renderBootMenu(client.MACAddress, "", true)
	if menu.NextBootImage != image.Name || menu.NextBootBlocked != "" || !strings.HasPrefix(menu.Script, "#!ipxe\n\ngoto iso") {
		t.Fatalf("eligible action was not used: %+v", menu)
	}
	stored, err = env.store.GetClient(client.MACAddress)
	if err != nil || stored.NextBootImage != "" {
		t.Fatalf("eligible action was not consumed: %+v %v", stored, err)
	}
}

func TestGroupNextBootReportsNoEligibleMembers(t *testing.T) {
	env := newAccessEnv(t)
	group := &models.ClientGroup{Name: "lab", Enabled: true}
	if err := env.store.CreateClientGroup(group); err != nil {
		t.Fatal(err)
	}
	client := createClient(t, env, &models.Client{MACAddress: "02:00:00:00:33:02", Enabled: true, ClientGroupID: &group.ID})
	path := fmt.Sprintf("/api/client-groups/next-boot?id=%d", group.ID)
	req := map[string]string{"image_filename": "missing.iso"}
	if code, body := env.doJSON(http.MethodPost, path, env.admin, req); code != http.StatusBadRequest || !strings.Contains(body, "ineligible") {
		t.Errorf("unexpected group response: %d %s", code, body)
	}
	task := &models.ScheduledTask{ClientGroupID: group.ID, ActionType: "next-boot", ActionParam: "missing.iso"}
	if status, detail := env.server.executeScheduledTask(t.Context(), task); status != "failed" {
		t.Errorf("scheduled action returned %s %s", status, detail)
	}
	if err := env.store.SetNextBootImage(client.MACAddress, "old.iso"); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{path, "/api/clients/next-boot"} {
		for _, key := range []string{"filename", "image_filename"} {
			if code, body := env.doJSON(http.MethodPost, url, env.admin, map[string]any{"mac_address": client.MACAddress, key: nil}); code != http.StatusBadRequest {
				t.Errorf("missing or null target at %s: %d %s", url, code, body)
			}
		}
	}
	client, err := env.store.GetClient(client.MACAddress)
	if err != nil {
		t.Fatal(err)
	}
	if client.NextBootImage != "old.iso" {
		t.Fatal("malformed request cleared a pending action")
	}
	client.Enabled = false
	if err := env.store.UpdateClient(client.MACAddress, client); err != nil {
		t.Fatal(err)
	}
	if code, body := env.doJSON(http.MethodPost, path, env.admin, map[string]string{"image_filename": ""}); code != http.StatusOK {
		t.Fatalf("clear: %d %s", code, body)
	}
	if stored, err := env.store.GetClient(client.MACAddress); err != nil || stored.NextBootImage != "" {
		t.Fatalf("disabled member retained queued action: %+v %v", stored, err)
	}
}

func TestNextBootWriteAndConsumeRespectClientChanges(t *testing.T) {
	env := newAccessEnv(t)
	c := createClient(t, env, &models.Client{MACAddress: "02:00:00:00:33:03", Enabled: true})
	mac := c.MACAddress
	for _, target := range []string{"old.iso", "new.iso"} {
		if err := env.store.SetNextBootImage(mac, target); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := env.store.ConsumeNextBootImage(mac, "old.iso"); err != nil || ok {
		t.Fatalf("stale request consumed replacement: %v %v", ok, err)
	}
	c.Enabled = false
	if err := env.store.UpdateClient(mac, c); err != nil {
		t.Fatal(err)
	}
	if ok, err := env.store.ConsumeNextBootImage(mac, "new.iso"); err != nil || ok {
		t.Errorf("consumed after disable: %v %v", ok, err)
	}
	if err := env.store.SetNextBootImage(mac, "late.iso"); err == nil {
		t.Error("queued after disable")
	}
	if stored, err := env.store.GetClient(mac); err != nil || stored.NextBootImage != "new.iso" {
		t.Errorf("replacement lost: %v", err)
	}
	if err := env.store.ClearNextBootImage(mac); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DeleteClient(mac); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SetNextBootImage(mac, "late.iso"); err == nil {
		t.Error("reported success after deletion")
	}
	if err := env.store.ClearNextBootImage(mac); err == nil {
		t.Error("reported clear after deletion")
	}
}

func TestGroupNextBootMixedEligibility(t *testing.T) {
	env := newAccessEnv(t)
	group := &models.ClientGroup{Name: "mixed", Enabled: true}
	if err := env.store.CreateClientGroup(group); err != nil {
		t.Fatal(err)
	}
	image := &models.Image{Name: "Installer", Filename: "installer.iso", Enabled: true, Public: true}
	if err := env.store.CreateImage(image); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		c := createClient(t, env, &models.Client{MACAddress: fmt.Sprintf("02:00:00:00:34:%02d", i), ClientGroupID: &group.ID, Enabled: true})
		c.Enabled, c.ShowPublicImages = i != 2, i != 1
		if err := env.store.UpdateClient(c.MACAddress, c); err != nil {
			t.Fatal(err)
		}
	}
	path := fmt.Sprintf("/api/client-groups/next-boot?id=%d", group.ID)
	if code, body := env.doJSON(http.MethodPost, path, env.admin, map[string]string{"image_filename": image.Filename}); code != http.StatusOK || !strings.Contains(body, "Updated 1") || !strings.Contains(body, "Skipped 2") {
		t.Fatalf("mixed group: %d %s", code, body)
	}
	for i, want := range []string{image.Filename, "", ""} {
		c, err := env.store.GetClient(fmt.Sprintf("02:00:00:00:34:%02d", i))
		if err != nil || c.NextBootImage != want {
			t.Fatalf("unexpected action on member %d: %v", i, err)
		}
	}
}
