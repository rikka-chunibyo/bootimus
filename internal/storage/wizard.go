package storage

import (
	"bootimus/internal/models"
	"gorm.io/gorm"
	"time"
)

// Only update the profile. Do not overwrite an administrator's concurrent
// edits or re-arm a queued action from an old copy of the client.
func saveWizardProfile(db *gorm.DB, mac, expected, profile string, restore bool) (bool, error) {
	q := db.Model(&models.Client{}).Where("mac_address = ? AND COALESCE(pxe_profile, '') = ?", mac, expected)
	updates := map[string]any{"pxe_profile": profile}
	if restore {
		q = q.Where("pxe_previous = ?", profile)
		updates["pxe_previous"] = nil
	} else {
		q = q.Where("COALESCE(pxe_trial_until, 0) <= ?", time.Now().Unix())
		updates["pxe_previous"] = gorm.Expr("COALESCE(pxe_previous, ?)", expected)
	}
	res := q.Updates(updates)
	return res.RowsAffected == 1, res.Error
}
