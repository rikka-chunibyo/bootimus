package server

import (
	"net/http"
	"strings"
	"testing"

	"bootimus/internal/usbboot"
)

func TestUSBBootstrap(t *testing.T) {
	env := newAccessEnv(t)
	const path = "/api/usb/bootstrap"
	for _, q := range []string{"?host=", "?host=127.0.0.1", "?host=0.0.0.0", "?host=999.1.1.1", "?host=bad%0Aecho", "?host=http://example.org", "?port=65536", "?port=0", "?port=bad"} {
		if code, _ := env.do(http.MethodGet, path+q, env.viewer); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	for _, tc := range []struct{ query, target string }{{"?host=boot.lan&port=9000", "boot.lan:9000"}, {"", "10.0.0.1:8080"}} {
		code, body := env.do(http.MethodGet, path+tc.query, env.viewer)
		if code != 200 || len(body) != usbboot.Size || body[510:512] != "\x55\xaa" || !strings.Contains(body, "BOOTX64 EFI") || !strings.Contains(body, "set target "+tc.target+"\n") || strings.Contains(body, "BOOTIMUS_USB_SCRIPT_V1") || !strings.Contains(body, "/inventory?mac=${netX/mac}") {
			t.Fatalf("bad USB image for %s: %d, %d bytes", tc.target, code, len(body))
		}
	}
}
