package server

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"bootimus/internal/models"
)

type menuPalette struct {
	Canvas        string `json:"canvas"`
	Text          string `json:"text"`
	Separator     string `json:"separator"`
	Highlight     string `json:"highlight"`
	HighlightText string `json:"highlight_text"`
	separatorANSI int
	highlightANSI int
}

func paletteFor(appearance models.MenuAppearance) menuPalette {
	var palette menuPalette
	switch appearance.Palette {
	case "amber":
		palette = menuPalette{"#16110a", "#f3e5ce", "#f7bb69", "#f7bb69", "#000000", 3, 3}
	case "classic":
		palette = menuPalette{"#000080", "#ffffff", "#00ffff", "#800000", "#ffffff", 6, 1}
	default:
		palette = menuPalette{"#121a29", "#e3ebf8", "#76cadd", "#76cadd", "#000000", 6, 6}
	}
	if appearance.TextColor != "" {
		palette.Text = appearance.TextColor
	}
	if appearance.HighlightColor != "" {
		palette.Highlight = appearance.HighlightColor
		palette.HighlightText = highlightText(palette.Highlight)
	}
	return palette
}

// Choose black or white for legibility on the selected row.
func highlightText(color string) string {
	value, _ := strconv.ParseUint(strings.TrimPrefix(color, "#"), 16, 32)
	red, green, blue := value>>16, (value>>8)&255, value&255
	if red*299+green*587+blue*114 >= 128000 {
		return "#000000"
	}
	return "#ffffff"
}

func menuAppearance(theme *models.MenuTheme) models.MenuAppearance {
	if theme == nil || theme.Appearance.Validate() != nil {
		return models.MenuAppearance{}
	}
	return theme.Appearance
}

func (mb *MenuBuilder) appearanceScript() string {
	appearance := menuAppearance(mb.theme)
	palette := paletteFor(appearance)
	var script strings.Builder
	// Probe for the optional console commands once. Signed or older loaders can
	// still launch the standard text menu.
	canvasANSI := 0
	if appearance.Palette == "classic" {
		canvasANSI = 4
	}
	fmt.Fprintf(&script, "colour --basic %d --rgb 0x%s 0 || goto bootimus-theme-done\n", canvasANSI, palette.Canvas[1:])
	background := "0"
	if appearance.Background != "" {
		base := "http://" + net.JoinHostPort(strings.Trim(mb.serverAddr, "[]"), strconv.Itoa(mb.httpPort))
		script.WriteString("set bootimus_canvas 0\n")
		fmt.Fprintf(&script, "console --picture %s/menu-background.png?%s && set bootimus_canvas 9 ||\n", base, url.Values{"name": {appearance.Background}}.Encode())
		background = "${bootimus_canvas}"
	} else if appearance.TextColor != "" || appearance.HighlightColor != "" {
		script.WriteString("console --x 800 --y 600 ||\n")
	}

	fmt.Fprintf(&script, "colour --basic 7 --rgb 0x%s 7 ||\n", palette.Text[1:])
	fmt.Fprintf(&script, "colour --basic %d --rgb 0x%s 6 ||\n", palette.separatorANSI, palette.Separator[1:])
	fmt.Fprintf(&script, "colour --basic %d --rgb 0x%s 4 ||\n", palette.highlightANSI, palette.Highlight[1:])
	fallbackText := 0
	if appearance.Palette == "classic" {
		fallbackText = 7
	}
	fmt.Fprintf(&script, "colour --basic %d --rgb 0x%s 2 ||\n", fallbackText, palette.HighlightText[1:])
	fmt.Fprintf(&script, "cpair --foreground 7 --background %s 0 ||\n", background)
	fmt.Fprintf(&script, "cpair --foreground 7 --background %s 1 ||\n", background)
	script.WriteString("cpair --foreground 2 --background 4 2 ||\n")
	fmt.Fprintf(&script, "cpair --foreground 6 --background %s 3 ||\n", background)
	script.WriteString(":bootimus-theme-done\n")
	return script.String()
}

// menuText keeps a user-provided menu title on a single iPXE command line.
func menuText(text string) string {
	return strings.Join(strings.Fields(strings.NewReplacer(";", " ", "&&", " ", "||", " ", "${", "{").Replace(text)), " ")
}
