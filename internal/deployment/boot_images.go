package deployment

import (
	"errors"
	"fmt"
	"log"

	"gorm.io/gorm"

	"bootimus/internal/models"
	"bootimus/internal/storage"
)

var ErrClientDisabled = errors.New("client is disabled")
var ErrSANUnavailable = errors.New("SAN target not found")
var ErrNextBootIneligible = errors.New("image is disabled, missing, or hidden by this client's boot settings")

// ValidateNextBoot checks the same image and deployment policies used by the PXE menu.
func ValidateNextBoot(store storage.Storage, client *models.Client, target string) error {
	if !client.Enabled {
		return ErrClientDisabled
	}
	if sanID, ok := models.ParseNextBootSAN(target); ok {
		_, err := store.GetSANTarget(sanID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSANUnavailable
		}
		return err
	}
	images, err := store.GetImagesForClient(client.MACAddress)
	if err != nil {
		return err
	}
	var group *models.ClientGroup
	if client.ClientGroupID != nil {
		group, _ = store.GetClientGroup(*client.ClientGroupID)
	}
	effective := Resolve(client, group, store.GetDeploymentProfile)
	for _, image := range ApplyProfileImages(store, images, client, group, effective) {
		if image.Enabled && image.Filename == target {
			return nil
		}
	}
	return ErrNextBootIneligible
}

func ApplyProfileImages(store storage.Storage, images []models.Image, client *models.Client, group *models.ClientGroup, eff Effective) []models.Image {
	if client == nil || store == nil {
		return images
	}
	if !eff.ShowPublicImages && client.ShowPublicImages {
		explicit := map[string]bool{}
		for _, f := range client.AllowedImages {
			explicit[f] = true
		}
		if group != nil {
			for _, f := range group.AllowedImages {
				explicit[f] = true
			}
		}
		if eff.ImageFilename != "" {
			explicit[eff.ImageFilename] = true
		}
		kept := images[:0]
		for _, img := range images {
			if !img.Public || explicit[img.Filename] {
				kept = append(kept, img)
			}
		}
		images = kept
	}
	if eff.ImageFilename == "" {
		return images
	}
	for _, img := range images {
		if img.Filename == eff.ImageFilename {
			return images
		}
	}
	img, err := store.GetImage(eff.ImageFilename)
	if err != nil || img == nil || !img.Enabled {
		return images
	}
	return append(images, *img)
}

// GroupNextBootResult accounts for every member, including disabled clients.
type GroupNextBootResult struct {
	Applied, Skipped, Failed int
}

func (r GroupNextBootResult) Summary() string {
	return fmt.Sprintf("Updated %d member(s). Skipped %d ineligible member(s). Failed %d.", r.Applied, r.Skipped, r.Failed)
}

func NextBootIneligible(err error) bool {
	return errors.Is(err, ErrClientDisabled) || errors.Is(err, ErrSANUnavailable) || errors.Is(err, ErrNextBootIneligible)
}

// ApplyGroupNextBoot uses an empty target to clear all members, including
// disabled clients that might otherwise run a stale action when re-enabled.
func ApplyGroupNextBoot(store storage.Storage, members []*models.Client, target string) GroupNextBootResult {
	var result GroupNextBootResult
	for _, client := range members {
		var err error
		if target == "" {
			err = store.ClearNextBootImage(client.MACAddress)
		} else if err = ValidateNextBoot(store, client, target); err == nil {
			err = store.SetNextBootImage(client.MACAddress, target)
		}
		switch {
		case err == nil:
			result.Applied++
		case NextBootIneligible(err):
			result.Skipped++
		default:
			log.Printf("Group next boot failed for %s: %v", client.MACAddress, err)
			result.Failed++
		}
	}
	return result
}
