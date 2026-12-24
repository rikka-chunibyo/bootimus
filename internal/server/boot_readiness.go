package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"bootimus/internal/bsdboot"
	"bootimus/internal/models"

	"gorm.io/gorm"
)

const gibibyte = 1 << 30

type bootReadinessCheck struct {
	Label   string `json:"label"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

func (s *Server) handleBootReadiness(w http.ResponseWriter, r *http.Request) {
	respond := func(status int, payload any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(payload)
	}
	fail := func(status int, message string) {
		respond(status, map[string]any{"success": false, "error": message})
	}
	if r.Method != http.MethodGet {
		fail(http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	query := r.URL.Query()
	filename := query.Get("filename")
	if !filepath.IsLocal(filename) || filename == "." {
		fail(http.StatusBadRequest, "An image filename is required")
		return
	}
	if s.config.Storage == nil {
		fail(http.StatusServiceUnavailable, "Boot readiness requires an image catalogue")
		return
	}
	image, err := s.config.Storage.GetImage(filename)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(http.StatusNotFound, "Image not found")
		return
	}
	if err != nil {
		fail(http.StatusInternalServerError, "Could not load image")
		return
	}

	var memory int64
	var arch, reportedArch, profile, cpu string
	if mac := query.Get("mac"); mac != "" {
		address, err := net.ParseMAC(mac)
		if err != nil || len(address) != 6 {
			fail(http.StatusBadRequest, "Invalid client MAC address")
			return
		}
		if c, e := s.config.Storage.GetClient(address.String()); e == nil {
			profile = c.EffectivePXEProfile()
		}
		inventory, err := s.config.Storage.GetLatestHardwareInventory(address.String())
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			fail(http.StatusInternalServerError, "Could not load client inventory")
			return
		}
		if err == nil {
			memory, reportedArch, cpu = inventory.Memory, inventory.BuildArch, inventory.CPU
		}
	}
	if value := query.Get("ram_gib"); value != "" {
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n < 1 {
			fail(http.StatusBadRequest, "RAM must be a positive whole number in GiB")
			return
		}
		memory = n * gibibyte
	}
	if value := query.Get("arch"); value != "" {
		arch = imageArchitecture(value)
		if arch == "" {
			fail(http.StatusBadRequest, "Unsupported client architecture")
			return
		}
	} else {
		// A 32-bit iPXE build can run on a 64-bit CPU.
		arch = imageArchitecture(reportedArch)
		if arch == "x86 (32-bit)" {
			switch {
			case strings.Contains(cpu, "LM=yes"):
				arch = "x86-64"
			case !strings.Contains(cpu, "LM=no"):
				arch = ""
			}
		}
	}

	archCheck := bootReadinessCheck{"Architecture", "info", "Select a client with inventory or enter its architecture to compare."}
	if mediaArch := imageArchitecture(filepath.Base(image.Filename)); mediaArch == "" {
		archCheck.Message = "The image filename does not identify a single architecture."
	} else if arch == "" {
		archCheck.Message = fmt.Sprintf("Image filename indicates %s. Client architecture is unknown.", mediaArch)
	} else if arch != mediaArch {
		archCheck.Level = "warning"
		archCheck.Message = fmt.Sprintf("Image filename indicates %s, but the client is %s. Verify that the image supports this board and firmware.", mediaArch, arch)
	} else {
		archCheck.Message = fmt.Sprintf("Image filename and client both indicate %s. Board and firmware support still need verification.", arch)
	}

	mediaSize := image.Size
	info, statErr := os.Stat(filepath.Join(s.config.ISODir, image.Filename))
	fileAvailable := statErr == nil && info.Mode().IsRegular() && info.Size() > 0
	if fileAvailable {
		mediaSize = info.Size()
	}

	mb := MenuBuilder{profileManager: s.config.ProfileManager, serverAddr: s.config.ServerAddr, httpPort: s.config.HTTPPort}
	_, remoteImages := s.remoteImages([]models.Image{*image})
	remoteAssets := remoteImages[image.ID] && image.BootMethod != "nfs" && image.BootMethod != "nbd" && image.BootScript == ""
	checks := []bootReadinessCheck{archCheck, mb.bootMemoryCheck(image, mediaSize, memory)}
	if profile == "signed" || profile == "signed-snp" {
		level, msg := "info", "A signed iPXE loader is selected. Firmware trust and target signatures must still be verified."
		if image.BootMethod == "kernel" && image.ShimPath == "" && !models.IsWindowsDistro(image.Distro) {
			level = "warning"
			msg = "No shim was detected. Check whether the firmware trusts the kernel before using Secure Boot."
		}
		checks = append(checks, bootReadinessCheck{"Secure Boot", level, msg})
	}
	if strings.Contains(cpu, "PAE=no") {
		checks = append(checks, bootReadinessCheck{"CPU", "warning", "No PAE detected. Choose a 32-bit kernel that does not require PAE."})
	}
	if memory > 0 && memory <= 2*gibibyte {
		msg := "Prefer a network installer or a supported NFS or NBD boot path to keep the ISO out of RAM."
		if memory < 512*1024*1024 {
			msg = "Prefer FreeDOS or small diagnostics. Even a network installer may exceed available RAM."
		}
		if image.BootMethod != "nfs" && image.BootMethod != "nbd" {
			checks[1].Message += " " + msg
		}
	}
	if remoteAssets {
		checks = append(checks, bootReadinessCheck{"Image file", "info", "This replica serves the boot assets from its primary. Their availability could not be checked locally."})
	} else if !fileAvailable {
		checks = append(checks, bootReadinessCheck{"Image file", "warning", "The image file is empty or unavailable on the server."})
	}
	if image.BootScript == "" {
		if image.BootMethod == "kernel" || image.BootMethod == "nfs" {
			switch {
			case !image.Extracted:
				checks = append(checks, bootReadinessCheck{"Extraction", "warning", "This boot mode needs extracted boot files. Extract the image before booting it."})
			case fileAvailable && image.ExtractedAt != nil && info.ModTime().After(*image.ExtractedAt):
				checks = append(checks, bootReadinessCheck{"Extraction", "warning", "The image file is newer than its extraction. Re-extract before using those boot files."})
			}
			if image.Extracted && !remoteAssets {
				if missing := missingImageBootFiles(s.config.ISODir, image); len(missing) != 0 {
					checks = append(checks, bootReadinessCheck{"Boot files", "warning", "Missing or empty: " + strings.Join(missing, ", ") + ". Re-extract before booting."})
				}
			}
		}
		switch {
		case image.BootMethod == "nfs" && !s.config.NFSEnabled:
			checks = append(checks, bootReadinessCheck{"NFS", "warning", "This boot mode requires the Bootimus NFS server to be enabled."})
		case image.BootMethod == "nbd" && !s.config.NBDEnabled:
			checks = append(checks, bootReadinessCheck{"NBD", "warning", "This boot mode requires the Bootimus NBD server to be enabled."})
		}
	}
	respond(http.StatusOK, map[string]any{"success": true, "data": checks})
}

// Check local files referenced by the generated Linux, NFS and Windows entries.
func missingImageBootFiles(isoDir string, image *models.Image) []string {
	cache := strings.TrimSuffix(image.Filename, filepath.Ext(image.Filename))
	var missing []string
	root, err := os.OpenRoot(isoDir)
	if err == nil {
		defer root.Close()
	}
	require := func(directory bool, paths ...string) {
		for _, name := range paths {
			if root == nil || !filepath.IsLocal(name) {
				continue
			}
			file := filepath.Join(cache, name)
			info, err := root.Stat(file)
			if err != nil {
				continue
			}
			if !directory && info.Mode().IsRegular() && info.Size() > 0 {
				return
			}
			if directory && info.IsDir() {
				dir, err := root.Open(file)
				if err == nil {
					entries, _ := dir.Readdirnames(1)
					dir.Close()
					if len(entries) > 0 {
						return
					}
				}
			}
		}
		missing = append(missing, strings.Join(paths, " or "))
	}
	switch {
	case image.BootMethod == "nfs":
		require(false, "vmlinuz")
		require(false, "initrd")
		require(true, "iso")
	case models.IsWindowsDistro(image.Distro):
		if image.BCDPath != "" && image.BootSDIPath != "" {
			require(false, filepath.Join("iso", image.BCDPath))
			require(false, filepath.Join("iso", image.BootSDIPath))
		}
		wim := windowsWIMFiles(image)
		for i := range wim {
			wim[i] = filepath.Join("iso", wim[i])
		}
		require(false, wim...)
	case !bsdboot.IsBSD(image.Distro):
		kernel, initrd := linuxKernelFiles(image)
		require(false, kernel)
		require(false, initrd)
		if image.ShimPath != "" {
			require(false, image.ShimPath)
		}
	}
	return missing
}

var architectureTokens = regexp.MustCompile(`x86[_-]64|[a-z0-9]+`)

func imageArchitecture(name string) string {
	var architecture string
	for _, token := range architectureTokens.FindAllString(strings.ToLower(name), -1) {
		var candidate string
		switch token {
		case "amd64", "x64", "x86_64", "x86-64":
			candidate = "x86-64"
		case "aarch64", "arm64":
			candidate = "ARM64"
		case "armhf", "armv7", "armv7l":
			candidate = "ARM (32-bit)"
		case "i386", "i486", "i586", "i686", "x86":
			candidate = "x86 (32-bit)"
		case "riscv64":
			candidate = "RISC-V (64-bit)"
		default:
			continue
		}
		if architecture != "" && architecture != candidate {
			return ""
		}
		architecture = candidate
	}
	return architecture
}

func (mb *MenuBuilder) bootMemoryCheck(image *models.Image, size, memory int64) bootReadinessCheck {
	check := bootReadinessCheck{"Memory", "info", "This boot method does not provide a full-ISO RAM estimate."}
	switch {
	case image.BootScript != "":
		check.Message = "This image uses a custom iPXE script. Its memory use cannot be estimated here."
		return check
	case image.BootMethod == "nfs" || image.BootMethod == "nbd":
		check.Message = "This mode streams media over the network. The installer or live system still needs its own RAM."
		return check
	case image.BootMethod != "kernel" || models.IsWindowsDistro(image.Distro) || bsdboot.IsBSD(image.Distro):
		return check
	}
	baseURL := fmt.Sprintf("http://%s", net.JoinHostPort(mb.serverAddr, strconv.Itoa(mb.httpPort)))
	encoded := encodePathSegments(image.Filename)
	isoURL := baseURL + "/isos/" + encoded
	params := mb.resolveBootParams(image, baseURL, encoded, encodePathSegments(strings.TrimSuffix(image.Filename, filepath.Ext(image.Filename))))
	loadsISO := image.Distro == "proxmox"
	for _, param := range strings.Fields(params) {
		key, value, found := strings.Cut(param, "=")
		if !found || (key != "iso-url" && key != "url" && key != "fetch") {
			continue
		}
		target, err := url.Parse(strings.Trim(value, `"'`))
		if err != nil || !strings.EqualFold(filepath.Ext(target.Path), ".iso") {
			continue
		}
		target.RawQuery, target.Fragment = "", ""
		if target.String() != isoURL {
			check.Message = "This configuration references another ISO. Its size is unknown, so it cannot be compared to client RAM."
			return check
		}
		loadsISO = true
	}
	if !loadsISO {
		return check
	}
	if size <= 0 {
		check.Message = "This mode loads the ISO into RAM. The image size is unknown."
		return check
	}
	isoGiB := float64(size) / gibibyte
	check.Message = fmt.Sprintf("This mode loads the %.2f GiB ISO into RAM, plus memory for the installer.", isoGiB)
	// Advisory allowance for the installer and unpacked initrd.
	reserve := int64(gibibyte / 2)
	switch image.Distro {
	case "proxmox":
		reserve = gibibyte
	case "ubuntu":
		reserve = 3 * gibibyte / 2
	}
	if memory > 0 && memory-size < reserve {
		check.Level = "warning"
		check.Message = fmt.Sprintf("The %.2f GiB ISO plus an estimated %.2f GiB for startup may exceed %.2f GiB of client RAM. Use a small network installer or a compatible streaming mode.", isoGiB, float64(reserve)/gibibyte, float64(memory)/gibibyte)
	}
	return check
}
