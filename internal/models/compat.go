package models

import (
	"os"
	"time"
)

func ValidPXEProfile(p string) bool {
	switch p {
	case "", "auto", "modern", "snp", "snp-all", "bios", "native", "vintage", "maximum", "minimal", "efi-classic", "efi-minimal", "ia32-classic", "ia32", "custom", "signed", "signed-snp":
		return true
	}
	return false
}

func (c *Client) EffectivePXEProfile() string {
	if c != nil {
		if c.PXETrial != "" && c.PXETrialUntil > time.Now().Unix() {
			return c.PXETrial
		}
		if c.PXEProfile != "" {
			return c.PXEProfile
		}
	}
	return os.Getenv("BOOTIMUS_PXE_PROFILE")
}
