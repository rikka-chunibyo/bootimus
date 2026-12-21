package server

import (
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bootimus/internal/models"
)

func previewResponse(t *testing.T, env *accessEnv, path string) bootMenuRender {
	t.Helper()
	code, body := env.do(http.MethodGet, path, env.admin)
	if code != http.StatusOK {
		t.Fatalf("GET %s: want 200, got %d %s", path, code, body)
	}
	var resp struct {
		Success bool           `json:"success"`
		Data    bootMenuRender `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if !resp.Success {
		t.Fatalf("GET %s: success=false", path)
	}
	return resp.Data
}

func TestMenuPreviewDoesNotConsumeNextBoot(t *testing.T) {
	env := newAccessEnv(t)
	img := &models.Image{Name: "Ubuntu", Filename: "ubuntu.iso", Enabled: true, Public: true}
	if err := env.store.CreateImage(img); err != nil {
		t.Fatal(err)
	}
	client := &models.Client{MACAddress: "aa:bb:cc:dd:ee:01", Name: "lab-01", Enabled: true, ShowPublicImages: true, Static: true}
	if err := env.store.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SetNextBootImage(client.MACAddress, img.Filename); err != nil {
		t.Fatal(err)
	}

	data := previewResponse(t, env, "/api/clients/menu-preview?mac=AA-BB-CC-DD-EE-01")
	if data.MAC != "aa:bb:cc:dd:ee:01" {
		t.Errorf("mac not normalised: %q", data.MAC)
	}
	if !data.KnownClient || data.ClientName != "lab-01" {
		t.Errorf("expected known client lab-01, got known=%v name=%q", data.KnownClient, data.ClientName)
	}
	if data.Kind != "menu" {
		t.Errorf("kind = %q, want menu", data.Kind)
	}
	if data.NextBootImage != "Ubuntu" {
		t.Errorf("next boot image = %q, want Ubuntu", data.NextBootImage)
	}
	if !strings.HasPrefix(data.Script, "#!ipxe") {
		t.Errorf("script does not look like iPXE:\n%s", data.Script)
	}

	stored, err := env.store.GetClient(client.MACAddress)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NextBootImage != img.Filename {
		t.Errorf("preview cleared the next boot image: %q", stored.NextBootImage)
	}
}

func TestMenuPreviewUnknownClient(t *testing.T) {
	env := newAccessEnv(t)
	data := previewResponse(t, env, "/api/clients/menu-preview")
	if data.MAC != "unknown" {
		t.Errorf("mac = %q, want unknown", data.MAC)
	}
	if data.KnownClient || data.ClientName != "" || data.NextBootImage != "" {
		t.Errorf("unexpected client details for anonymous preview: %+v", data)
	}
	if data.Kind != "menu" || !strings.Contains(data.Script, "#!ipxe") {
		t.Errorf("unexpected preview for anonymous client: %+v", data)
	}
	if code, _ := env.do(http.MethodPost, "/api/clients/menu-preview", env.admin); code != http.StatusMethodNotAllowed {
		t.Errorf("POST menu-preview: want 405, got %d", code)
	}
}

func TestInventoryWithoutDatabaseRedirectsToMenu(t *testing.T) {
	server := &Server{config: &Config{}}
	req := httptest.NewRequest(http.MethodGet, "/inventory?mac=AA-BB-CC-DD-EE-01", nil)
	rec := httptest.NewRecorder()
	server.handleInventoryReport(rec, req)
	location, err := rec.Result().Location()
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{"mac": {"aa:bb:cc:dd:ee:01"}}.Encode()
	if rec.Code != http.StatusTemporaryRedirect || location.Path != "/menu.ipxe" || location.RawQuery != want {
		t.Fatalf("want redirect to menu for reported MAC, got %d %s", rec.Code, location)
	}
}

func TestThemedMenuDraftAndSavedPreview(t *testing.T) {
	env := newAccessEnv(t)
	group := &models.ImageGroup{Name: "Linux", Enabled: true}
	if err := env.store.CreateImageGroup(group); err != nil {
		t.Fatal(err)
	}
	for _, item := range []*models.Image{
		{Name: "Debian", Filename: "debian.iso", Size: 1 << 30, Enabled: true, Public: true},
		{Name: "Ubuntu", Filename: "ubuntu.iso", Size: 2 << 30, Enabled: true, Public: true, GroupID: &group.ID},
	} {
		if err := env.store.CreateImage(item); err != nil {
			t.Fatal(err)
		}
	}
	theme := menuPreviewDraft{
		Title: "Lab Boot", MenuTimeout: 15, DefaultMenuItem: "local",
		Appearance: models.MenuAppearance{Palette: "amber", Compact: true, HighlightColor: "#613399", Background: "boot screen.png"},
	}
	code, body := env.doJSON(http.MethodPut, "/api/theme", env.admin, theme)
	if code != http.StatusOK {
		t.Fatalf("save theme: %d %s", code, body)
	}
	// Older API clients can update the title without dropping appearance settings.
	code, body = env.doJSON(http.MethodPut, "/api/theme", env.admin, map[string]any{
		"title": "Lab Boot", "menu_timeout": 15, "default_menu_item": "local",
	})
	if code != http.StatusOK {
		t.Fatalf("save legacy settings: %d %s", code, body)
	}
	const endpoint = "/api/clients/menu-preview"
	preview := previewResponse(t, env, endpoint)
	if preview.Menu == nil || len(preview.Menu.Screens) != 2 {
		t.Fatalf("unexpected menu: %+v", preview.Menu)
	}
	main := preview.Menu.Screens[0]
	if preview.Menu.Initial != "start" || main.Title != "Lab Boot" || main.Default != "local" || main.TimeoutMS != 15000 {
		t.Fatalf("unexpected initial menu: %+v", main)
	}
	if preview.Menu.Palette.Highlight != "#613399" || preview.Menu.Background != "boot screen.png" {
		t.Fatalf("appearance missing: %+v", preview.Menu)
	}
	if !strings.Contains(preview.Script, "console --picture http://10.0.0.1:8080/menu-background.png?name=boot+screen.png && set bootimus_canvas 9 ||") ||
		!strings.Contains(preview.Script, "colour --basic 3 --rgb 0x613399 4 ||") ||
		strings.Contains(preview.Script, "Debian (") || strings.Contains(preview.Script, "Ubuntu (") {
		t.Fatalf("unexpected themed script:\n%s", preview.Script)
	}
	if len(main.Items) < 5 || main.Items[0].ID != "local" || main.Items[1].Label != "Installers:" || main.Items[2].Label != "Debian" || main.Items[4].Label != "Linux" ||
		preview.Menu.Screens[1].Title != "Lab Boot - Linux" {
		t.Fatalf("expected installer above the groups: %+v", preview.Menu.Screens)
	}

	theme.Title, theme.MenuTimeout, theme.Appearance = "Draft", 0, models.MenuAppearance{Palette: "classic"}
	raw, err := json.Marshal(theme)
	if err != nil {
		t.Fatal(err)
	}
	query := url.Values{"draft": {string(raw)}}.Encode()
	draft := previewResponse(t, env, endpoint+"?"+query)
	if draft.Menu.Screens[0].Title != "Draft" || draft.Menu.Screens[0].TimeoutMS != 0 || !strings.Contains(draft.Script, "Debian (1.0 GB)") {
		t.Fatalf("draft changes missing: %+v", draft.Menu)
	}
	if after := previewResponse(t, env, endpoint); after.Script != preview.Script {
		t.Fatal("preview draft changed saved settings")
	}

	theme.Appearance.HighlightColor = "invalid"
	code, _ = env.doJSON(http.MethodPut, "/api/theme", env.admin, theme)
	if code != http.StatusBadRequest {
		t.Fatalf("invalid palette override: want 400, got %d", code)
	}
}

func TestPreviewBackgroundReadDoesNotChangePublicFiles(t *testing.T) {
	env := newAccessEnv(t)
	dir := filepath.Join(env.server.config.DataDir, "files")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "lab.png"))
	if err != nil {
		t.Fatal(err)
	}
	err = png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/theme/background?name=lab.png"
	if code, _ := env.do(http.MethodGet, endpoint, env.viewer); code != http.StatusNotFound {
		t.Fatalf("unregistered background: got %d", code)
	}
	entry := &models.CustomFile{Filename: "lab.png", OriginalName: "lab.png", Public: true}
	if err := env.store.CreateCustomFile(entry); err != nil {
		t.Fatal(err)
	}
	if code, body := env.do(http.MethodGet, endpoint, env.viewer); code != http.StatusOK || !strings.HasPrefix(body, "\x89PNG") {
		t.Fatalf("public PNG: got %d", code)
	}
	if _, err := env.store.GetCustomFileByFilename(entry.Filename); err != nil {
		t.Fatalf("background read changed file registration: %v", err)
	}
}
