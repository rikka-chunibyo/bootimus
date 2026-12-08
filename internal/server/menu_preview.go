package server

import (
	"fmt"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"bootimus/internal/models"
)

type menuPreviewDraft struct {
	Title           string                `json:"title"`
	MenuTimeout     int                   `json:"menu_timeout"`
	DefaultMenuItem string                `json:"default_menu_item"`
	Appearance      models.MenuAppearance `json:"appearance"`
}

func (draft menuPreviewDraft) validate() error {
	if len(draft.Title) > 400 || draft.MenuTimeout < 0 || draft.MenuTimeout > 86400 {
		return fmt.Errorf("invalid menu title or timeout")
	}
	switch draft.DefaultMenuItem {
	case "", "local", "shell", "reboot":
	default:
		return fmt.Errorf("invalid default menu item")
	}
	return draft.Appearance.Validate()
}

func (draft *menuPreviewDraft) apply(saved *models.MenuTheme) *models.MenuTheme {
	if draft == nil {
		return saved
	}
	var theme models.MenuTheme
	if saved != nil {
		theme = *saved
	}
	theme.Title = draft.Title
	theme.MenuTimeout = draft.MenuTimeout
	theme.DefaultMenuItem = draft.DefaultMenuItem
	theme.Appearance = draft.Appearance
	return &theme
}

type menuPreview struct {
	Palette    menuPalette         `json:"palette"`
	Background string              `json:"background,omitempty"`
	Screens    []menuPreviewScreen `json:"screens"`
	Initial    string              `json:"initial,omitempty"`
	Automatic  string              `json:"automatic,omitempty"`
}

type menuPreviewScreen struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Items     []menuPreviewItem `json:"items"`
	Default   string            `json:"default,omitempty"`
	TimeoutMS int               `json:"timeout_ms"`
}

type menuPreviewItem struct {
	ID    string `json:"id,omitempty"`
	Label string `json:"label"`
}

var previewMenuLabel = regexp.MustCompile(`^(start|choice|tools|group[0-9]+)$`)
var previewAutoLabel = regexp.MustCompile(`^(iso[0-9]+|diskimaging|san)$`)

// describeMenu reads only menus produced by Bootimus. It never runs an iPXE
// command. Reading the rendered script keeps order, labels and defaults aligned
// with the menu served to the selected client.
func describeMenu(script string, appearance models.MenuAppearance) *menuPreview {
	preview := &menuPreview{Palette: paletteFor(appearance), Background: appearance.Background}
	seen := make(map[string]bool)
	label := ""
	var screen *menuPreviewScreen
	for _, line := range strings.Split(script, "\n") {
		switch {
		case strings.HasPrefix(line, ":"):
			label = strings.TrimPrefix(line, ":")
			screen = nil
		case strings.HasPrefix(line, "goto ") && label == "" && previewAutoLabel.MatchString(strings.TrimPrefix(line, "goto ")):
			preview.Automatic = strings.TrimPrefix(line, "goto ")
		case strings.HasPrefix(line, "menu ") && previewMenuLabel.MatchString(label) && !seen[label]:
			seen[label] = true
			if preview.Initial == "" {
				preview.Initial = label
			}
			preview.Screens = append(preview.Screens, menuPreviewScreen{ID: label, Title: strings.TrimPrefix(line, "menu "), Items: []menuPreviewItem{}})
			screen = &preview.Screens[len(preview.Screens)-1]
		case screen != nil && strings.HasPrefix(line, "item --gap --"):
			screen.Items = append(screen.Items, menuPreviewItem{Label: strings.TrimSpace(strings.TrimPrefix(line, "item --gap --"))})
		case screen != nil && strings.HasPrefix(line, "item "):
			id, text, ok := strings.Cut(strings.TrimPrefix(line, "item "), " ")
			if ok {
				screen.Items = append(screen.Items, menuPreviewItem{ID: id, Label: text})
			}
		case screen != nil && strings.HasPrefix(line, "choose "):
			flags := strings.Fields(strings.SplitN(line, " || ", 2)[0])
			for i := 1; i+1 < len(flags); i++ {
				switch flags[i] {
				case "--default":
					screen.Default = flags[i+1]
				case "--timeout":
					screen.TimeoutMS, _ = strconv.Atoi(flags[i+1])
				}
			}
			screen = nil
		}
	}
	return preview
}

func (s *Server) handleMenuBackground(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" || (models.MenuAppearance{Background: name}).Validate() != nil || s.config.Storage == nil {
		http.NotFound(w, r)
		return
	}
	background, err := s.config.Storage.GetCustomFileByFilename(name)
	if err != nil || !background.Public || background.ImageID != nil {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.config.DataDir, "files"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	const maxBackgroundSize = 4 << 20
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBackgroundSize {
		http.NotFound(w, r)
		return
	}
	config, err := png.DecodeConfig(file)
	if err != nil || config.Width > 4096 || config.Height > 2160 {
		http.NotFound(w, r)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	http.ServeContent(w, r, name, info.ModTime(), file)
}
