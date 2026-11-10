// Command nginx-log-index-module builds a persistent access-log index on the
// node and answers search, dashboard and status actions for the controller.
// The index lives below NGINX_UI_MODULE_DATA_DIR, so it survives restarts and
// never has to travel back to the controller.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"

	"github.com/0xJacky/Nginx-UI/internal/logindexnode"
)

type request struct {
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

func main() {
	index, err := logindexnode.Open("")
	if err != nil {
		write(map[string]string{"error": err.Error()})
		return
	}
	defer index.Close()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			write(map[string]string{"error": "invalid request"})
			continue
		}
		write(handle(index, input))
	}
}

func handle(index *logindexnode.Index, input request) any {
	switch input.Action {
	case "index.search":
		var params logindexnode.SearchRequest
		if err := json.Unmarshal(input.Params, &params); err != nil {
			return map[string]string{"error": fmt.Sprintf("invalid search params: %v", err)}
		}
		response, err := index.Search(params)
		if err != nil {
			return map[string]string{"error": err.Error()}
		}
		return response
	case "index.dashboard":
		var params logindexnode.DashboardRequest
		if err := json.Unmarshal(input.Params, &params); err != nil {
			return map[string]string{"error": fmt.Sprintf("invalid dashboard params: %v", err)}
		}
		response, err := index.Dashboard(params)
		if err != nil {
			return map[string]string{"error": err.Error()}
		}
		return response
	case "index.status":
		if err := index.Ensure(0); err != nil {
			return map[string]string{"error": err.Error()}
		}
		response, err := index.Status()
		if err != nil {
			return map[string]string{"error": err.Error()}
		}
		return response
	case "index.ensure":
		if err := index.Ensure(0); err != nil {
			return map[string]string{"error": err.Error()}
		}
		return map[string]string{"ok": "true"}
	case "index.rebuild":
		if err := index.Rebuild(0); err != nil {
			return map[string]string{"error": err.Error()}
		}
		response, err := index.Status()
		if err != nil {
			return map[string]string{"error": err.Error()}
		}
		return response
	default:
		return map[string]string{"error": "unsupported action " + input.Action}
	}
}

func write(value any) {
	_ = json.NewEncoder(os.Stdout).Encode(value)
}
