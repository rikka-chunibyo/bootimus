package models

import (
	"fmt"
	"regexp"
	"strings"
)

// MenuAppearance is shared by the saved theme and a read-only preview draft.
type MenuAppearance struct {
	Palette        string `json:"palette"`
	TextColor      string `json:"text_color"`
	HighlightColor string `json:"highlight_color"`
	Compact        bool   `json:"compact"`
	Background     string `json:"background"`
}

var menuHexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
var menuBackground = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9._ -]{0,119}\.png$`)

func (a MenuAppearance) Validate() error {
	switch a.Palette {
	case "", "slate", "amber", "classic":
	default:
		return fmt.Errorf("unknown boot menu palette")
	}
	for _, color := range []string{a.TextColor, a.HighlightColor} {
		if color != "" && !menuHexColor.MatchString(color) {
			return fmt.Errorf("menu colors must use #RRGGBB")
		}
	}
	if a.Background != "" && (!menuBackground.MatchString(a.Background) || strings.Contains(a.Background, "..")) {
		return fmt.Errorf("choose a PNG filename from Public Files")
	}
	return nil
}
