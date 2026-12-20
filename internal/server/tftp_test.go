package server

import (
	"net"
	"net/http"
	"testing"
	"unicode/utf8"

	"bootimus/internal/models"
)

func TestSanitiseTFTPFilename(t *testing.T) {
	cases := map[string]string{
		"bootimus.efi":                       "bootimus.efi",
		"7efcf632/start4.elf":                "7efcf632/start4.elf",
		"bootimus.efi\xff Linux/5.10.66_s5":  "bootimus.efi",
		"bootimus.efi\x00":                   "bootimus.efi",
		"undionly.kpxe\r\nX-User-Agent: foo": "undionly.kpxe",
		"\xffbootimus.efi":                   "",
	}
	for in, want := range cases {
		got := sanitiseTFTPFilename(in)
		if got != want {
			t.Errorf("sanitiseTFTPFilename(%q) = %q, want %q", in, got, want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("sanitiseTFTPFilename(%q) returned invalid UTF-8 %q", in, got)
		}
	}
}

func TestLegacyOptionHeaderTFTPRequest(t *testing.T) {
	s, _ := newBootloaderSelectionTestServer(t)
	var good, malformed tftpCapture
	if err := s.serveTFTPFile("undionly.kpxe", &good); err != nil {
		t.Fatal(err)
	}
	if err := s.serveTFTPFile("undionly.kpxea\x11", &malformed); err != nil {
		t.Fatal(err)
	}
	if good.Len() == 0 || good.String() != malformed.String() {
		t.Fatal("wrong legacy loader")
	}
	for _, name := range []string{"custom.kpxea\x11", "undionly.kpxea", "dir/undionly.kpxea\x11", "undionly.kpxeabc\x11"} {
		if sanitiseTFTPFilename(name) == "undionly.kpxe" {
			t.Fatalf("unexpected rewrite of %q", name)
		}
	}
}

func TestPerClientBootfilePreference(t *testing.T) {
	env := newAccessEnv(t)
	const mac = "00:02:e3:4c:b0:48"
	addr, _ := net.ParseMAC(mac)
	createClient(t, env, &models.Client{MACAddress: mac, Enabled: true})
	for _, omit := range []bool{true, false} {
		code, body := env.doJSON(http.MethodPut, "/api/clients?mac="+mac, env.admin, map[string]bool{"proxy_dhcp_no_bootfile_option": omit})
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		got := env.server.proxyDHCPClientOptions(addr)
		if got.OmitBootfile != omit || got.OmitVendor {
			t.Fatalf("option 67=%v: %+v", omit, got)
		}
	}
}
