// Command nginx-geoip-module serves the GeoIP status endpoint as an external controller module.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/geolite"
)

type request struct {
	Action string `json:"action"`
	Params struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"params"`
}

type status struct {
	Exists       bool   `json:"exists"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			_ = encoder.Encode(map[string]string{"error": "invalid request"})
			continue
		}
		if input.Action != "http" || strings.TrimSuffix(input.Params.Path, "/") != "/api/geolite/status" {
			_ = encoder.Encode(map[string]any{"status": 404, "content_type": "application/json", "body": `{"message":"not found"}`})
			continue
		}
		availability := geolite.CurrentAvailability()
		payload := status{Exists: availability.Exists, Path: availability.Path, Size: availability.Size}
		if !availability.LastModified.IsZero() {
			payload.LastModified = availability.LastModified.Format(time.RFC3339)
		}
		_ = encoder.Encode(payload)
	}
	_ = fmt.Sprint
}
