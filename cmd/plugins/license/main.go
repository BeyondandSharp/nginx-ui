// Command nginx-license-module serves the license inventory as an external controller module.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/license"
)

type request struct {
	Action string `json:"action"`
	Params struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"params"`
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
		payload, err := handle(input)
		if err != nil {
			_ = encoder.Encode(map[string]any{"status": 500, "content_type": "application/json", "body": fmt.Sprintf(`{"message":%q}`, err.Error())})
			continue
		}
		_ = encoder.Encode(payload)
	}
}

func handle(input request) (any, error) {
	if input.Action != "http" {
		return nil, fmt.Errorf("unsupported action %q", input.Action)
	}
	switch strings.TrimSuffix(input.Params.Path, "/") {
	case "/api/licenses":
		return license.GetLicenseInfo()
	case "/api/licenses/backend":
		return license.GetBackendLicenses()
	case "/api/licenses/frontend":
		return license.GetFrontendLicenses()
	case "/api/licenses/stats":
		return license.GetLicenseStats()
	}
	return nil, fmt.Errorf("unknown path %q", input.Params.Path)
}
