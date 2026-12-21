package server

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"

	"bootimus/bootloaders"
	"bootimus/internal/usbboot"
)

func (s *Server) handleUSBBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	host, port := s.config.ServerAddr, s.config.HTTPPort
	if q.Get("defaults") == "1" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"host": host, "port": port})
		return
	}
	if q.Has("host") {
		host = q.Get("host")
	}
	if q.Has("port") {
		port, _ = strconv.Atoi(q.Get("port"))
	}
	if !usbboot.ValidHost(host) || port < 1 || port > 65535 {
		http.Error(w, "Enter a LAN IPv4 address or DNS name and an HTTP port from 1 to 65535.", http.StatusBadRequest)
		return
	}
	format := q.Get("format")
	if format != "" && format != "img" {
		var data []byte
		var err error
		switch format {
		case "dsk", "iso", "diag":
			data, err = usbboot.Legacy(host, port, format == "dsk", format == "diag")
			if format == "diag" {
				format = "iso"
			}
		case "pxe", "efi", "lkrn":
			name := "ipxe." + format
			if format == "efi" {
				name = "bootimus.efi"
			}
			data, _, err = bootloaders.Resolve("", name)
		default:
			http.Error(w, "Unknown format", 400)
			return
		}
		if err != nil {
			http.Error(w, "Media unavailable", 500)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename=bootimus."+format)
		w.Write(data)
		return
	}
	image, err := usbboot.Image(host, port)
	if err != nil {
		log.Printf("USB bootstrap: %v", err)
		http.Error(w, "USB image unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(usbboot.Size))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="bootimus-usb.img"`)
	if _, err := io.Copy(w, image); err != nil {
		log.Printf("USB bootstrap: %v", err)
	}
}
