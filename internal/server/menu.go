package server

import (
	"bootimus/internal/autoinstall"
	"bootimus/internal/bsdboot"
	"bootimus/internal/diskimage"
	"bootimus/internal/imagescan"
	"bootimus/internal/models"
	"bootimus/internal/profiles"
	"bootimus/internal/tools"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type MenuBuilder struct {
	legacyText         bool
	lowMemory          map[uint]bool
	images             []models.Image
	groups             []*models.ImageGroup
	theme              *models.MenuTheme
	macAddress         string
	serverAddr         string
	httpPort           int
	nfsPort            int
	groupStack         []uint
	enabledTools       []tools.EnabledTool
	nextBootImageID    uint
	profileManager     *profiles.Manager
	autoInstallTypes   map[uint]string
	autoInstallChoices map[uint][]string
	forceLocalDefault  bool
	remoteBase         string
	remoteImages       map[uint]bool
	diskBoot           *diskimage.Boot
	sanTarget          *models.SANTarget
	sanDefault         bool
	nextBootSAN        bool
	profileImageID     uint
	bootAuthURL        string
	bootAccess         bootMenuAccess
}

func (s *Server) resolveSANTarget(client *models.Client) (*models.SANTarget, bool) {
	if client == nil || s.config.Storage == nil {
		return nil, false
	}
	eff, _ := s.effectiveFor(client)
	targetID := eff.SANTargetID
	bootDefault := eff.BootFromSAN
	if targetID == nil {
		return nil, false
	}
	target, err := s.config.Storage.GetSANTarget(*targetID)
	if err != nil {
		log.Printf("Warning: SAN target %d for client %s not found: %v", *targetID, client.MACAddress, err)
		return nil, false
	}
	return target, bootDefault
}

func (s *Server) generateIPXEMenuWithAccess(images []models.Image, macAddress string, nbID uint, nextBootSANID uint, access bootMenuAccess) string {
	var theme *models.MenuTheme
	if s.config.Storage != nil {
		var err error
		theme, err = s.config.Storage.GetMenuTheme()
		if err != nil {
			log.Printf("Warning: Failed to load menu theme: %v", err)
			return bootProtectionUnavailable()
		}
	}
	return s.newMenuBuilder(images, macAddress, nbID, nextBootSANID, access, theme).Build()
}

func (s *Server) newMenuBuilder(images []models.Image, macAddress string, nbID uint, nextBootSANID uint, access bootMenuAccess, theme *models.MenuTheme) *MenuBuilder {
	var groups []*models.ImageGroup
	var client *models.Client

	if s.config.Storage != nil {
		var err error
		groups, err = s.config.Storage.ListImageGroups()
		if err != nil {
			log.Printf("Warning: Failed to load image groups: %v", err)
		}

		if c, err := s.config.Storage.GetClient(macAddress); err == nil {
			client = c
		}
	}

	var enabledTools []tools.EnabledTool
	if s.toolsManager != nil {
		serverURL := fmt.Sprintf("http://%s:%d", s.config.ServerAddr, s.config.HTTPPort)
		enabledTools = s.toolsManager.GetEnabledTools(serverURL)
	}

	sanTarget, sanDefault := s.resolveSANTarget(client)
	nextBootSAN := false
	if nextBootSANID != 0 && s.config.Storage != nil {
		if t, err := s.config.Storage.GetSANTarget(nextBootSANID); err == nil {
			sanTarget = t
			nextBootSAN = true
		}
	}

	var diskBoot *diskimage.Boot
	if s.diskImages != nil {
		if job := s.diskImages.ActiveJob(macAddress); job != nil {
			boot, err := s.diskImages.Boot(job, enabledTools)
			if err != nil {
				log.Printf("Disk imaging: cannot boot job %d for %s: %v", job.ID, macAddress, err)
			} else {
				diskBoot = boot
			}
		}
	}

	var profileImageID uint
	if client != nil {
		eff, _ := s.effectiveFor(client)
		profileImageID = s.profileInstallImageID(client, eff, images)
	}

	autoInstallTypes := make(map[uint]string)
	autoInstallChoices := make(map[uint][]string)
	for i := range images {
		if images[i].BootMethod != "kernel" {
			continue
		}
		autoInstallChoices[images[i].ID] = s.autoInstallChoices(&images[i], client)
		if t := s.resolveAutoInstallType(&images[i], client); t != "" {
			autoInstallTypes[images[i].ID] = t
		}
	}

	mb := &MenuBuilder{
		images:             images,
		groups:             groups,
		theme:              theme,
		macAddress:         macAddress,
		serverAddr:         s.config.ServerAddr,
		httpPort:           s.config.HTTPPort,
		nfsPort:            s.config.NFSPort,
		enabledTools:       enabledTools,
		nextBootImageID:    nbID,
		profileManager:     s.config.ProfileManager,
		autoInstallTypes:   autoInstallTypes,
		autoInstallChoices: autoInstallChoices,
		forceLocalDefault:  client != nil && client.EnrollmentState == models.EnrollmentStateInstalled,
		diskBoot:           diskBoot,
		sanTarget:          sanTarget,
		sanDefault:         sanDefault,
		nextBootSAN:        nextBootSAN,
		profileImageID:     profileImageID,
		bootAuthURL:        s.bootAuthenticationURL(),
		bootAccess:         access,
	}
	profile := client.EffectivePXEProfile()
	mb.legacyText = profile == "vintage" || profile == "maximum" || profile == "minimal" || (client != nil && client.PXEText)
	if client != nil && (mb.legacyText || client.PXEFilter) {
		if inv, err := s.config.Storage.GetLatestHardwareInventory(macAddress); err == nil && inv != nil {
			mb.lowMemory = make(map[uint]bool)
			for i := range mb.images {
				img := &mb.images[i]
				if img.ID == nbID || img.ID == access.imageID {
					continue
				}
				if inv.Memory > 0 && mb.bootMemoryCheck(img, img.Size, inv.Memory).Level == "warning" {
					mb.lowMemory[img.ID] = true
				}
				if client.PXEFilter && ((strings.Contains(inv.CPU, "LM=no") && imageArchitecture(img.Filename) == "x86-64") || (inv.Platform == "pcbios" && img.BootMethod == "uki")) {
					img.Enabled = false
				}
			}
		}
	}
	mb.remoteBase, mb.remoteImages = s.remoteImages(images)

	return mb
}

func (mb *MenuBuilder) Build() string {
	var sb strings.Builder

	sb.WriteString("#!ipxe\n\n")
	if mb.bootAccess.imageID != 0 {
		fmt.Fprintf(&sb, "goto iso%d\n", mb.bootAccess.imageID)
		sb.WriteString(mb.buildImageBootSections())
		sb.WriteString(":uki_needs_uefi\necho This image needs UEFI.\n:failed\necho Boot failed. Return to the menu and try again.\nsleep 2\n:start\nexit\n")
		return sb.String()
	}
	if mb.bootAccess.session != "" {
		fmt.Fprintf(&sb, "set bootimus_session %s\n", mb.bootAccess.session)
	}
	if mb.diskBoot != nil {
		sb.WriteString("goto diskimaging\n\n")
	} else if mb.hasEnabledImage(mb.nextBootImageID) {
		sb.WriteString(fmt.Sprintf("goto iso%d\n\n", mb.nextBootImageID))
	} else if mb.nextBootSAN && mb.sanTarget != nil {
		sb.WriteString("goto san\n\n")
	}
	if !mb.legacyText {
		sb.WriteString(mb.appearanceScript())
	}
	sb.WriteString(mb.buildMainMenu())
	sb.WriteString(mb.buildGroupMenus())
	sb.WriteString(mb.buildRecoveryMenu())
	sb.WriteString(mb.buildImageBootSections())
	sb.WriteString(mb.buildDiskImagingSection())
	sb.WriteString(mb.buildFooter())

	return sb.String()
}

func (mb *MenuBuilder) buildDiskImagingSection() string {
	if mb.diskBoot == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(":diskimaging\n")
	sb.WriteString(fmt.Sprintf("echo %s...\n", mb.diskBoot.Label))
	sb.WriteString(mb.bootEvent("diskimage", "1"))
	params := mb.diskBoot.Params
	if !hasInitrdParam(params) {
		params = strings.TrimSpace("initrd=initrd " + params)
	}
	sb.WriteString(fmt.Sprintf("kernel %s %s || goto failed\n", mb.diskBoot.KernelURL, params))
	sb.WriteString(fmt.Sprintf("initrd --name initrd %s || goto failed\n", mb.diskBoot.InitrdURL))
	sb.WriteString("boot || goto failed\n\n")
	return sb.String()
}

func (mb *MenuBuilder) hasEnabledImage(id uint) bool {
	if id == 0 {
		return false
	}
	for i := range mb.images {
		if mb.images[i].ID == id && mb.images[i].Enabled {
			return true
		}
	}
	return false
}

func (mb *MenuBuilder) menuTimeoutMs() int {
	if mb.theme != nil && mb.theme.MenuTimeout == 0 {
		return 0
	}
	if mb.theme != nil && mb.theme.MenuTimeout > 0 {
		return mb.theme.MenuTimeout * 1000
	}
	return 30000
}

func (mb *MenuBuilder) resolveDefaultItem(visibleGroups []*models.ImageGroup, ungroupedImages []models.Image) string {
	if mb.hasEnabledImage(mb.nextBootImageID) {
		return fmt.Sprintf("iso%d", mb.nextBootImageID)
	}
	if mb.sanTarget != nil && (mb.nextBootSAN || mb.sanDefault) {
		return "san"
	}
	if mb.hasEnabledImage(mb.profileImageID) {
		return fmt.Sprintf("iso%d", mb.profileImageID)
	}
	if mb.forceLocalDefault {
		return "local"
	}
	if mb.theme != nil {
		switch mb.theme.DefaultMenuItem {
		case "local", "shell", "reboot":
			return mb.theme.DefaultMenuItem
		}
	}
	if len(visibleGroups) > 0 {
		return fmt.Sprintf("group%d", visibleGroups[0].ID)
	}
	if len(ungroupedImages) > 0 {
		return fmt.Sprintf("iso%d", ungroupedImages[0].ID)
	}
	return "local"
}

func (mb *MenuBuilder) menuTitle() string {
	if mb.legacyText {
		return "Bootimus - Legacy mode"
	}
	if mb.theme != nil {
		if title := menuText(mb.theme.Title); title != "" {
			return title
		}
	}
	return "Bootimus - Boot Menu"
}

func encodePathSegments(path string) string {
	segments := strings.Split(filepath.ToSlash(path), "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return strings.Join(segments, "/")
}

func (mb *MenuBuilder) buildMainMenu() string {
	var sb strings.Builder

	sb.WriteString(":start\n")
	sb.WriteString(fmt.Sprintf("menu %s\n", mb.menuTitle()))

	rootGroups := mb.getRootGroups()
	ungroupedImages := mb.getUngroupedImages()

	var visibleGroups []*models.ImageGroup
	for _, group := range rootGroups {
		if group.Enabled && mb.groupHasImages(group.ID) {
			visibleGroups = append(visibleGroups, group)
		}
	}

	// iPXE scrolls the selected item into view. Keep the safe default
	// above the installers so a long list opens on its first page.
	defaultItem := mb.resolveDefaultItem(visibleGroups, ungroupedImages)
	const localItem = "item local Boot from Local Disk\n"
	if defaultItem == "local" {
		sb.WriteString(localItem)
	}

	if len(ungroupedImages) > 0 {
		sb.WriteString("item --gap -- Installers:\n")
		for _, img := range ungroupedImages {
			mb.writeInstallerItem(&sb, img)
		}
	}

	if len(visibleGroups) > 0 {
		sb.WriteString("item --gap -- Image Groups:\n")
		for _, group := range visibleGroups {
			fmt.Fprintf(&sb, "item group%d %s\n", group.ID, group.Name)
		}
	}

	if len(mb.enabledTools) > 0 {
		sb.WriteString("item --gap -- Recovery:\n")
		sb.WriteString("item tools Recovery Tools >>\n")
	}

	if mb.sanTarget != nil {
		sb.WriteString("item --gap -- SAN:\n")
		sb.WriteString(fmt.Sprintf("item san Boot from SAN: %s\n", mb.sanTarget.Name))
	}

	sb.WriteString("item --gap -- Options:\n")
	if mb.bootAccess.session != "" {
		sb.WriteString("item lock Lock network-boot menu\n")
	}
	if mb.legacyText {
		sb.WriteString("item netdiag Network diagnostics\n")
	}
	if defaultItem != "local" {
		sb.WriteString(localItem)
	}
	sb.WriteString("item shell Drop to iPXE shell\n")
	sb.WriteString("item reboot Reboot\n")
	timeoutMs := mb.menuTimeoutMs()
	if mb.nextBootImageID > 0 && timeoutMs == 0 {
		timeoutMs = 10000 // 10s override when next boot is set but global timeout is disabled
	}

	if timeoutMs > 0 {
		sb.WriteString(fmt.Sprintf("choose --default %s --timeout %d selected || goto start\n", defaultItem, timeoutMs))
	} else {
		sb.WriteString(fmt.Sprintf("choose --default %s selected || goto start\n", defaultItem))
	}
	sb.WriteString("goto ${selected}\n\n")
	if mb.legacyText {
		sb.WriteString(":netdiag\nifstat ||\nroute ||\necho Platform ${platform} - memory ${memsize} MiB - MAC ${netX/mac}\nprompt Press any key ||\ngoto start\n")
	}

	return sb.String()
}

func (mb *MenuBuilder) buildGroupMenus() string {
	var sb strings.Builder

	for _, group := range mb.groups {
		if !group.Enabled || !mb.groupHasImages(group.ID) {
			continue
		}

		sb.WriteString(fmt.Sprintf(":group%d\n", group.ID))
		sb.WriteString(fmt.Sprintf("menu %s - %s\n", mb.menuTitle(), group.Name))

		childGroups := mb.getChildGroups(group.ID)
		groupImages := mb.getGroupImages(group.ID)

		if len(childGroups) > 0 {
			var visibleChildren []*models.ImageGroup
			for _, child := range childGroups {
				if child.Enabled && mb.groupHasImages(child.ID) {
					visibleChildren = append(visibleChildren, child)
				}
			}
			if len(visibleChildren) > 0 {
				sb.WriteString("item --gap -- Subgroups:\n")
				for _, child := range visibleChildren {
					sb.WriteString(fmt.Sprintf("item group%d %s\n", child.ID, child.Name))
				}
			}
		}

		if len(groupImages) > 0 {
			sb.WriteString("item --gap -- Installers:\n")
			for _, img := range groupImages {
				mb.writeInstallerItem(&sb, img)
			}
		}

		sb.WriteString("item --gap -- Navigation:\n")
		if parent := mb.findGroup(group.ParentID); parent != nil {
			sb.WriteString(fmt.Sprintf("item group%d Back to %s\n", parent.ID, parent.Name))
		} else {
			sb.WriteString("item start Back to Main Menu\n")
		}
		sb.WriteString("item local Boot from Local Disk\n")
		sb.WriteString("item shell Drop to iPXE shell\n")
		sb.WriteString("item reboot Reboot\n")
		if timeoutMs := mb.menuTimeoutMs(); timeoutMs > 0 {
			sb.WriteString(fmt.Sprintf("choose --timeout %d selected || goto group%d\n", timeoutMs, group.ID))
		} else {
			sb.WriteString(fmt.Sprintf("choose selected || goto group%d\n", group.ID))
		}
		sb.WriteString("goto ${selected}\n\n")
	}

	return sb.String()
}

func (mb *MenuBuilder) writeInstallerItem(sb *strings.Builder, image models.Image) {
	if mb.legacyText {
		name := strings.Map(func(r rune) rune {
			if r < 32 || r > 126 {
				return '-'
			}
			return r
		}, image.Name)
		if len(name) > 48 {
			name = name[:48]
		}
		fmt.Fprintf(sb, "item iso%d %s", image.ID, name)
		if mb.lowMemory[image.ID] {
			sb.WriteString(" [RAM risk]")
		}
		sb.WriteByte('\n')
		return
	}
	fmt.Fprintf(sb, "item iso%d %s", image.ID, image.Name)
	if !menuAppearance(mb.theme).Compact {
		fmt.Fprintf(sb, " (%s)", formatSize(image.Size))
	}
	if image.Extracted {
		sb.WriteString(" [kernel]")
	}
	sb.WriteByte('\n')
}

func (mb *MenuBuilder) buildImageBootSections() string {
	var sb strings.Builder

	for _, img := range mb.images {
		if !img.Enabled {
			continue
		}

		sb.WriteString(fmt.Sprintf(":iso%d\n", img.ID))
		if (img.BootPasswordRequired || img.BootPasswordHash != "") && mb.bootAccess.imageID != img.ID {
			sb.WriteString(mb.buildImagePasswordGate(img.ID))
			continue
		}
		sb.WriteString(mb.buildAutoInstallChoiceMenu(&img))
		sb.WriteString(fmt.Sprintf("echo Booting %s...\n", img.Name))
		sb.WriteString(mb.bootEvent("image", strconv.FormatUint(uint64(img.ID), 10)))

		encodedFilename := encodePathSegments(img.Filename)
		cacheDir := encodePathSegments(strings.TrimSuffix(img.Filename, filepath.Ext(img.Filename)))

		if img.BootScript != "" {
			sb.WriteString(mb.expandPlaceholders(&img, img.BootScript, mb.assetBase(&img), encodedFilename, cacheDir))
			sb.WriteString("\n")
			sb.WriteString(mb.imageSectionReturn(&img))
			continue
		}

		switch img.BootMethod {
		case "nbd":
			sb.WriteString("echo Using NBD (Network Block Device) mount...\n")
			sb.WriteString(fmt.Sprintf("kernel http://%s:%d/bootenv/vmlinuz-lts || goto failed\n", mb.serverAddr, mb.httpPort))
			sb.WriteString(fmt.Sprintf("initrd http://%s:%d/bootenv/initramfs-bootimus || goto failed\n", mb.serverAddr, mb.httpPort))
			sb.WriteString(fmt.Sprintf("imgargs vmlinuz-lts init=/init iso=%s server=%s nbdport=10809 console=tty0 console=ttyS0\n", encodedFilename, mb.serverAddr))
			sb.WriteString("boot || goto failed\n")

		case "nfs":
			sb.WriteString("echo Using NFS root (streamed, low memory)...\n")
			nfsPath := strings.TrimSuffix(img.Filename, filepath.Ext(img.Filename))
			sb.WriteString(fmt.Sprintf("kernel http://%s:%d/boot/%s/vmlinuz initrd=initrd root=/dev/nfs boot=casper netboot=nfs nfsroot=%s:/%s/iso,vers=3,tcp,port=%d,mountport=%d,nolock ip=dhcp || goto failed\n", mb.serverAddr, mb.httpPort, cacheDir, mb.serverAddr, nfsPath, mb.nfsPort, mb.nfsPort))
			sb.WriteString(fmt.Sprintf("initrd http://%s:%d/boot/%s/initrd || goto failed\n", mb.serverAddr, mb.httpPort, cacheDir))
			sb.WriteString("boot || goto failed\n")

		case "kernel":
			sb.WriteString("echo Loading kernel and initrd...\n")
			if mb.autoInstallTypes[img.ID] != "" {
				sb.WriteString("echo Auto-install enabled for this image\n")
			}

			sb.WriteString(mb.buildKernelBootSection(&img, encodedFilename, cacheDir))

		case imagescan.BootMethodUKI:
			baseURL := mb.assetBase(&img)
			params := mb.resolveBootParams(&img, baseURL, encodedFilename, cacheDir)
			if params != "" {
				params = " " + params
			}
			sb.WriteString("iseq ${platform} efi || goto uki_needs_uefi\n")
			sb.WriteString(fmt.Sprintf("kernel %s/isos/%s?mac=%s%s || goto failed\n", baseURL, encodedFilename, mb.macAddress, params))
			sb.WriteString("boot || goto failed\n")

		default:
			sb.WriteString(fmt.Sprintf("sanboot --no-describe --drive 0x80 %s/isos/%s?mac=%s || goto failed\n", mb.assetBase(&img), encodedFilename, mb.macAddress))
		}

		sb.WriteString(mb.imageSectionReturn(&img))
	}

	return sb.String()
}

func (mb *MenuBuilder) bootEvent(kind, value string) string {
	if mb.macAddress == "" || mb.macAddress == "unknown" {
		return ""
	}
	return fmt.Sprintf("chain --autofree http://%s:%d/boot-event?mac=%s&%s=%s ||\n", mb.serverAddr, mb.httpPort, mb.macAddress, kind, value)
}

func (mb *MenuBuilder) imageSectionReturn(img *models.Image) string {
	if mb.bootAccess.imageID != 0 {
		return "exit\n"
	}
	if img.GroupID != nil {
		return fmt.Sprintf("goto group%d\n", *img.GroupID)
	}
	return "goto start\n"
}

func linuxKernelFiles(img *models.Image) (kernel, initrd string) {
	kernel, initrd = img.KernelOverride, img.InitrdOverride
	if kernel == "" {
		kernel = "vmlinuz"
	}
	if initrd == "" {
		initrd = "initrd"
	}
	return
}

func windowsWIMFiles(img *models.Image) []string {
	if img.WIMPath != "" {
		return []string{img.WIMPath}
	}
	return []string{"sources/boot.wim", "SOURCES/BOOT.WIM"}
}

func (mb *MenuBuilder) buildKernelBootSection(img *models.Image, encodedFilename, cacheDir string) string {
	var sb strings.Builder

	localURL := fmt.Sprintf("http://%s:%d", mb.serverAddr, mb.httpPort)
	baseURL := mb.assetBase(img)

	autoInstallParam := mb.buildAutoInstallParam(img, localURL, encodedFilename)

	bootParams := mb.resolveBootParams(img, baseURL, encodedFilename, cacheDir)
	if strings.Contains(autoInstallParam, "ds=nocloud-net") {
		fields := strings.Fields(bootParams)
		kept := fields[:0]
		for _, f := range fields {
			if f != "ds=nocloud" {
				kept = append(kept, f)
			}
		}
		bootParams = strings.Join(kept, " ")
	}
	if bootParams != "" {
		bootParams = " " + bootParams
	}

	switch {
	case bsdboot.IsBSD(img.Distro):
		sb.WriteString(fmt.Sprintf("echo %s boots through its own network loader served over TFTP\n", bsdboot.DisplayName(img.Distro)))
		sb.WriteString(fmt.Sprintf("chain %s/bsd/%s/boot.ipxe?mac=%s&platform=${platform}&buildarch=${buildarch} || goto failed\n", baseURL, cacheDir, mb.macAddress))

	case models.IsWindowsDistro(img.Distro):
		bootParams = wimbootArgs(bootParams)
		if img.WIMIndex > 0 && !hasParam(bootParams, "index") {
			bootParams = strings.TrimSpace(bootParams + fmt.Sprintf(" index=%d", img.WIMIndex))
		}
		if bootParams != "" {
			bootParams = " " + bootParams
		}
		sb.WriteString("echo Loading Windows boot files via wimboot...\n")
		sb.WriteString("imgfree\n")
		sb.WriteString(fmt.Sprintf("kernel %s/wimboot%s || goto failed\n", localURL, bootParams))
		if len(mb.autoInstallChoices[img.ID]) > 0 {
			sb.WriteString(fmt.Sprintf("initrd --name AutoUnattend.xml %s/autoinstall/%s?mac=%s&choice=${bootimus_answer} AutoUnattend.xml || goto failed\n", localURL, encodedFilename, mb.macAddress))
		} else if mb.autoInstallTypes[img.ID] == "autounattend" {
			sb.WriteString(fmt.Sprintf("initrd --name AutoUnattend.xml %s/autoinstall/%s?mac=%s AutoUnattend.xml || goto failed\n", localURL, encodedFilename, mb.macAddress))
		}
		if img.BCDPath != "" && img.BootSDIPath != "" {
			sb.WriteString(fmt.Sprintf("initrd --name BCD %s/boot/%s/iso/%s BCD || goto failed\n", baseURL, cacheDir, encodePathSegments(img.BCDPath)))
			sb.WriteString(fmt.Sprintf("initrd --name boot.sdi %s/boot/%s/iso/%s boot.sdi || goto failed\n", baseURL, cacheDir, encodePathSegments(img.BootSDIPath)))
		}
		for i, wimPath := range windowsWIMFiles(img) {
			if i > 0 {
				sb.WriteString(" || ")
			}
			fmt.Fprintf(&sb, "initrd --name boot.wim %s/boot/%s/iso/%s boot.wim", baseURL, cacheDir, encodePathSegments(wimPath))
		}
		sb.WriteString(" || goto failed\n")
		sb.WriteString("boot || goto failed\n")

	default:
		kernelPath, initrdPath := linuxKernelFiles(img)
		initrdName := ""
		if img.InitrdOverride != "" {
			initrdName = "--name initrd "
		}
		sb.WriteString(fmt.Sprintf("kernel %s/boot/%s/%s%s%s || goto failed\n", baseURL, cacheDir, encodePathSegments(kernelPath), autoInstallParam, bootParams))
		sb.WriteString(fmt.Sprintf("initrd %s%s/boot/%s/%s || goto failed\n", initrdName, baseURL, cacheDir, encodePathSegments(initrdPath)))
		if img.Distro == autoinstall.DistroProxmox {
			sb.WriteString(fmt.Sprintf("initrd %s/isos/%s?mac=%s proxmox.iso || goto failed\n", baseURL, encodedFilename, mb.macAddress))
		}
		if img.ShimPath != "" {
			sb.WriteString(fmt.Sprintf("iseq ${platform} efi && shim %s/boot/%s/%s ||\n", baseURL, cacheDir, encodePathSegments(img.ShimPath)))
		}
		sb.WriteString("boot || goto failed\n")
	}

	return sb.String()
}

func (mb *MenuBuilder) buildAutoInstallParam(img *models.Image, baseURL, encodedFilename string) string {
	scriptType := mb.autoInstallTypes[img.ID]
	if scriptType == "" {
		return ""
	}

	installURL := fmt.Sprintf("%s/autoinstall/%s?mac=%s", baseURL, encodedFilename, mb.macAddress)

	switch scriptType {
	case autoinstall.TypePreseed:
		return fmt.Sprintf(" auto=true priority=critical url=%s", installURL)
	case autoinstall.TypeKickstart:
		return fmt.Sprintf(" inst.ks=%s", installURL)
	case autoinstall.TypeAutoinstall:
		return fmt.Sprintf(" autoinstall ds=nocloud-net;s=%s/autoinstall/%s/mac/%s/", baseURL, encodedFilename, mb.macAddress)
	case autoinstall.TypeAutoYaST:
		return fmt.Sprintf(" autoyast=%s", installURL)
	case autoinstall.TypeAgama:
		return fmt.Sprintf(" inst.auto=%s", installURL)
	case autoinstall.TypeIgnition:
		if img.Distro == autoinstall.DistroFlatcar {
			return fmt.Sprintf(" flatcar.first_boot=1 ignition.config.url=%s", installURL)
		}
		return fmt.Sprintf(" ignition.config.url=%s ignition.firstboot ignition.platform.id=metal", installURL)
	default:
		return ""
	}
}

var wimbootKeys = map[string]bool{
	"rawbcd":     true,
	"rawwim":     true,
	"gui":        true,
	"linear":     true,
	"quiet":      true,
	"pause":      true,
	"index":      true,
	"initrdfile": true,
}

func wimbootArgs(params string) string {
	var kept []string
	for _, f := range strings.Fields(params) {
		key, _, _ := strings.Cut(f, "=")
		if wimbootKeys[key] {
			kept = append(kept, f)
		}
	}
	return strings.Join(kept, " ")
}

func hasInitrdParam(params string) bool {
	return hasParam(params, "initrd")
}

func hasParam(params, key string) bool {
	for _, f := range strings.Fields(params) {
		if strings.HasPrefix(f, key+"=") {
			return true
		}
	}
	return false
}

func (mb *MenuBuilder) resolveBootParams(img *models.Image, baseURL, encodedFilename, cacheDir string) string {
	params := img.BootParams

	if params == "" && mb.profileManager != nil && img.Distro != "" {
		hasSquashfs := img.SquashfsPath != ""
		params = mb.profileManager.GetBootParams(img.Distro, hasSquashfs)
	}

	if params == "" && !models.IsWindowsDistro(img.Distro) && img.BootMethod != imagescan.BootMethodUKI {
		params = fmt.Sprintf("iso-url=%s/isos/%s ip=dhcp", baseURL, encodedFilename)
	}

	return mb.expandPlaceholders(img, params, baseURL, encodedFilename, cacheDir)
}

func (mb *MenuBuilder) expandPlaceholders(img *models.Image, text, baseURL, encodedFilename, cacheDir string) string {
	text = strings.ReplaceAll(text, "{{BASE_URL}}", baseURL)
	text = strings.ReplaceAll(text, "{{CACHE_DIR}}", cacheDir)
	text = strings.ReplaceAll(text, "{{FILENAME}}", encodedFilename)
	text = strings.ReplaceAll(text, "{{IMAGE_FILENAME}}", encodedFilename)
	text = strings.ReplaceAll(text, "{{SERVER_ADDR}}", mb.serverAddr)
	text = strings.ReplaceAll(text, "{{MAC}}", mb.macAddress)
	text = strings.ReplaceAll(text, "{{AUTOINSTALL_URL}}", fmt.Sprintf("http://%s:%d/autoinstall/%s?mac=%s", mb.serverAddr, mb.httpPort, encodedFilename, mb.macAddress))
	if img.SquashfsPath != "" {
		text = strings.ReplaceAll(text, "{{SQUASHFS}}", fmt.Sprintf("%s/boot/%s/%s", baseURL, cacheDir, img.SquashfsPath))
	}

	return text
}

func (mb *MenuBuilder) buildRecoveryMenu() string {
	var sb strings.Builder

	if len(mb.enabledTools) > 0 {
		sb.WriteString(":tools\n")
		sb.WriteString(fmt.Sprintf("menu %s - Recovery Tools\n", mb.menuTitle()))
		for _, t := range mb.enabledTools {
			sb.WriteString(fmt.Sprintf("item tool-%s %s\n", t.Name, t.DisplayName))
		}
		sb.WriteString("item --gap --\n")
		sb.WriteString("item start << Back to main menu\n")
		sb.WriteString("choose selected || goto start\n")
		sb.WriteString("goto ${selected}\n\n")
	}
	return sb.String()
}

func (mb *MenuBuilder) buildFooter() string {
	var sb strings.Builder

	for _, t := range mb.enabledTools {
		sb.WriteString(fmt.Sprintf(":tool-%s\n", t.Name))
		sb.WriteString(fmt.Sprintf("echo Booting %s...\n", t.DisplayName))
		sb.WriteString(mb.bootEvent("tool", url.QueryEscape(t.Name)))

		switch t.BootMethod {
		case tools.BootMethodWimboot:
			sb.WriteString("imgfree\n")
			sb.WriteString(fmt.Sprintf("kernel http://%s:%d/wimboot || goto failed\n", mb.serverAddr, mb.httpPort))
			sb.WriteString(fmt.Sprintf("initrd --name BCD %s BCD || goto failed\n", t.BCDURL))
			sb.WriteString(fmt.Sprintf("initrd --name boot.sdi %s boot.sdi || goto failed\n", t.BootSDIURL))
			sb.WriteString(fmt.Sprintf("initrd --name boot.wim %s boot.wim || goto failed\n", t.KernelURL))
			sb.WriteString("boot || goto failed\n\n")
		case tools.BootMethodChainEFIx64:
			sb.WriteString(fmt.Sprintf("iseq ${platform} efi && iseq ${buildarch} x86_64 || goto tool-%s-unsupported\n", t.Name))
			sb.WriteString(fmt.Sprintf("chain %s || goto failed\ngoto tools\n", t.KernelURL))
			sb.WriteString(fmt.Sprintf(":tool-%s-unsupported\necho This tool requires x86-64 UEFI.\ngoto failed\n\n", t.Name))
		case "chain":
			if t.KernelURLBIOS != "" {
				sb.WriteString(fmt.Sprintf("iseq ${platform} efi && chain %s || chain %s || goto failed\n\n", t.KernelURL, t.KernelURLBIOS))
			} else {
				sb.WriteString(fmt.Sprintf("chain %s || goto failed\n\n", t.KernelURL))
			}
		case "memdisk":
			sb.WriteString(fmt.Sprintf("initrd %s || goto failed\n", t.KernelURL))
			sb.WriteString("chain memdisk raw || goto failed\n\n")
		default:
			params := t.BootParams
			if t.InitrdURL != "" && !hasInitrdParam(params) {
				params = strings.TrimSpace("initrd=initrd " + params)
			}
			sb.WriteString(fmt.Sprintf("kernel %s %s || goto failed\n", t.KernelURL, params))
			if t.InitrdURL != "" {
				sb.WriteString(fmt.Sprintf("initrd --name initrd %s || goto failed\n", t.InitrdURL))
			}
			sb.WriteString("boot || goto failed\n\n")
		}
	}

	sb.WriteString(mb.buildSANBootSection())
	if mb.bootAccess.session != "" {
		sb.WriteString(":lock\nclear bootimus_password\nclear bootimus_session\nexit\n")
	}

	sb.WriteString(":local\n")
	sb.WriteString(mb.bootEvent("local", "1"))
	sb.WriteString(`clear bootimus_password
clear bootimus_session
echo Booting from local disk...
set localboot 1
isset ${bootimus-usb} && exit ||
iseq ${platform} pcbios && sanboot --no-describe --drive 0x80 ||
exit

:shell
clear bootimus_password
clear bootimus_session
echo Dropping to iPXE shell...
shell

:reboot
clear bootimus_password
clear bootimus_session
reboot

:uki_needs_uefi
echo This image is a unified kernel image and needs a UEFI client.
goto failed

:failed
echo Boot failed. Check the error above.
imgfree ||
prompt Press any key to return to the menu... ||
goto start
`)
	return sb.String()
}

func (mb *MenuBuilder) getRootGroups() []*models.ImageGroup {
	var result []*models.ImageGroup
	for _, group := range mb.groups {
		if group.ParentID == nil && group.Enabled {
			result = append(result, group)
		}
	}
	return result
}

func (mb *MenuBuilder) findGroup(id *uint) *models.ImageGroup {
	if id == nil {
		return nil
	}
	for _, group := range mb.groups {
		if group.ID == *id {
			return group
		}
	}
	return nil
}

func (mb *MenuBuilder) getChildGroups(parentID uint) []*models.ImageGroup {
	var result []*models.ImageGroup
	for _, group := range mb.groups {
		if group.ParentID != nil && *group.ParentID == parentID && group.Enabled {
			result = append(result, group)
		}
	}
	return result
}

func (mb *MenuBuilder) getUngroupedImages() []models.Image {
	var result []models.Image
	for _, img := range mb.images {
		if img.GroupID == nil && img.Enabled {
			result = append(result, img)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return strings.ToLower(result[i].Name) < strings.ToLower(result[j].Name)
	})
	return result
}

func (mb *MenuBuilder) groupHasImages(groupID uint) bool {
	if len(mb.getGroupImages(groupID)) > 0 {
		return true
	}
	for _, child := range mb.getChildGroups(groupID) {
		if child.Enabled && mb.groupHasImages(child.ID) {
			return true
		}
	}
	return false
}

func (mb *MenuBuilder) getGroupImages(groupID uint) []models.Image {
	var result []models.Image
	for _, img := range mb.images {
		if img.GroupID != nil && *img.GroupID == groupID && img.Enabled {
			result = append(result, img)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return strings.ToLower(result[i].Name) < strings.ToLower(result[j].Name)
	})
	return result
}

func formatSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func (mb *MenuBuilder) buildSANBootSection() string {
	if mb.sanTarget == nil {
		return ""
	}
	t := mb.sanTarget
	var sb strings.Builder
	sb.WriteString(":san\n")
	sb.WriteString(fmt.Sprintf("echo Booting from SAN target %s...\n", t.Name))
	sb.WriteString(mb.bootEvent("san", strconv.FormatUint(uint64(t.ID), 10)))
	if iqn := t.ResolveInitiatorIQN(mb.macAddress); iqn != "" {
		sb.WriteString(fmt.Sprintf("set initiator-iqn %s\n", iqn))
	}
	if t.CHAPUsername != "" {
		sb.WriteString(fmt.Sprintf("set username %s\n", t.CHAPUsername))
		sb.WriteString(fmt.Sprintf("set password %s\n", t.CHAPPassword))
	}
	if t.ReverseCHAPUsername != "" {
		sb.WriteString(fmt.Sprintf("set reverse-username %s\n", t.ReverseCHAPUsername))
		sb.WriteString(fmt.Sprintf("set reverse-password %s\n", t.ReverseCHAPPassword))
	}
	sb.WriteString(fmt.Sprintf("sanboot --no-describe --drive 0x80 %s || goto failed\n\n", t.URI))
	return sb.String()
}

func (mb *MenuBuilder) assetBase(img *models.Image) string {
	if mb.remoteBase != "" && img != nil && mb.remoteImages[img.ID] {
		return mb.remoteBase
	}
	return fmt.Sprintf("http://%s:%d", mb.serverAddr, mb.httpPort)
}

const ipxeLocalBootCheck = "isset ${localboot} && goto localboot ||\n"

const ipxeLocalBootTail = `
:localboot
isset ${bootimus-embed} && exit ||
echo Returning to the firmware boot order...
exit 1
`
