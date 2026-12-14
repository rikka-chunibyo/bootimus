package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestE2E(t *testing.T) {
	cfg := loadConfig(t)
	h := &harness{t: t, cfg: cfg}
	qemuBinary(t)
	h.net = h.setupNetwork()
	b := h.startBootimus()
	b.mustAPI(http.MethodPut, "/api/theme", map[string]any{
		"title": serialMenuTitle, "menu_timeout": 0, "default_menu_item": "local",
		"appearance": map[string]any{"palette": "amber", "background": "unavailable.png"},
	})

	t.Run("BIOSMenu", func(t *testing.T) {
		h.sub(t).menuStage(b, macBIOS, false)
	})
	t.Run("UEFIMenu", func(t *testing.T) {
		h.sub(t).menuStage(b, macUEFI, true)
	})
	t.Run("AlpineNextBoot", func(t *testing.T) {
		h.sub(t).alpineStage(b)
	})
	t.Run("ProxyDHCPEvents", func(t *testing.T) {
		h.sub(t).proxyDHCPStage(b)
	})
	t.Run("BIOSLocalDisk", func(t *testing.T) {
		h.sub(t).localDiskStage(b, macBIOSLocal, false)
	})
	t.Run("UEFILocalDisk", func(t *testing.T) {
		h.sub(t).localDiskStage(b, macUEFILocal, true)
	})
}

func (h *harness) menuStage(b *bootimus, mac string, uefi bool) {
	t := h.t
	t.Helper()
	b.t = t
	name := "bios"
	bootfile := loaderBIOS
	if uefi {
		name = "uefi"
		bootfile = loaderUEFI
	}
	staging := h.stagingDir(b)
	v := h.startVM(vmOptions{name: name, mac: mac, uefi: uefi, bootfile: bootfile, tftpDir: staging})

	if uefi && h.cfg.uefiMode != "direct" {
		h.waitFor(h.scale(90*time.Second), "firmware PXE to reach iPXE or give up", func() (bool, string) {
			return v.serialContains(serialBanner) || v.serialContains(serialNoBootUEFI) || v.serialContains(serialPXEFailed) || v.exited(), v.serialTail()
		})
	}
	if uefi && !v.serialContains(serialBanner) {
		if h.cfg.uefiMode == "pxe" {
			t.Fatalf("firmware PXE did not reach iPXE and %s=pxe forbids the direct launch fallback:\n%s", envUEFIMode, v.serialTail())
		}
		v.stop()
		t.Logf("firmware PXE did not reach iPXE (%s); launching %s from a FAT volume instead, so the firmware's own download of the loader is not exercised", strings.TrimSpace(truncate(v.serialTail(), 200)), loaderUEFI)
		fat := h.fatDirWith(name, h.cfg.repoRoot+"/bootloaders/default/"+loaderUEFI)
		v = h.startVM(vmOptions{name: name + "-direct", mac: mac, uefi: true, tftpDir: staging, fatDir: fat})
	}

	h.waitFor(h.scale(90*time.Second), "iPXE banner on the "+name+" serial console", func() (bool, string) {
		return v.serialContains(serialBanner), v.serialTail()
	})
	h.waitFor(h.scale(90*time.Second), name+" client discovered with inventory", func() (bool, string) {
		known, detail := b.clientKnown(mac)
		if !known {
			return false, "client: " + detail
		}
		inv := b.inventory(mac)
		if inv == nil {
			return false, "no inventory yet"
		}
		return strings.EqualFold(fmt.Sprint(inv["mac_address"]), mac), fmt.Sprintf("inventory for %v", inv["mac_address"])
	})
	if inv := b.inventory(mac); inv != nil && !strings.Contains(strings.ToUpper(fmt.Sprint(inv["manufacturer"])), "QEMU") {
		t.Logf("%s: firmware exposed no SMBIOS manufacturer to iPXE (manufacturer=%v product=%v)", name, inv["manufacturer"], inv["product"])
	}
	h.waitFor(h.scale(30*time.Second), name+" menu request in the server log", func() (bool, string) {
		return b.logContains("Client Connected: MAC " + mac), tail(b.logPath, 5)
	})
	h.waitFor(h.scale(60*time.Second), name+" menu title on the serial console", func() (bool, string) {
		return v.serialContains(serialMenuTitle), v.serialTail()
	})
	if v.serialContains("colour: command not found") || v.serialContains("cpair: command not found") ||
		v.serialContains("console: command not found") {
		t.Fatalf("bundled %s loader lacks the menu console commands:\n%s", name, v.serialTail())
	}
	trace := b.mustAPI(http.MethodGet, "/api/clients/pxe-attempts?mac="+mac, nil)
	observed := fmt.Sprint(trace["data"])
	if !strings.Contains(observed, "iPXE inventory received") || !strings.Contains(observed, "Boot menu") {
		t.Errorf("PXE attempt is missing guest stages: %s", observed)
	}
	if h.net.mode == networkBridge {
		h.waitFor(h.scale(15*time.Second), name+" proxyDHCP reply recorded", func() (bool, string) {
			return b.proxyDHCPReplied(mac)
		})
		if !b.logContains("TFTP: Client requesting file: " + bootfile) {
			t.Errorf("Bootimus TFTP never served %s; log tail:\n%s", bootfile, tail(b.logPath, 20))
		}
		if !b.logContains("TFTP: Serving dynamic autoexec.ipxe") {
			t.Errorf("Bootimus TFTP never served autoexec.ipxe")
		}
	}
	v.stop()
}

func (h *harness) proxyDHCPStage(b *bootimus) {
	t := h.t
	t.Helper()
	b.t = t
	if h.net.mode != networkBridge {
		t.Skip("proxyDHCP is only exercised on the bridge network")
	}
	for _, mac := range []string{macBIOS, macUEFI, macAlpine} {
		if ok, detail := b.proxyDHCPReplied(mac); !ok {
			t.Errorf("%s", detail)
		}
	}
	out := b.mustAPI(http.MethodGet, "/api/proxydhcp/events", nil)
	if enabled, _ := out["enabled"].(bool); !enabled {
		t.Errorf("proxyDHCP reports disabled: %v", out)
	}
}

func httpGet(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}
