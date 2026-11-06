package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
)

var localFSHookOnce sync.Once

// EnableLocalWriteHook routes controller-local nginx writes through the
// nginx-apply module. Module failures fall back to the original local write so
// a missing plugin cannot make the controller unusable.
func EnableLocalWriteHook() {
	localFSHookOnce.Do(func() {
		nginx.SetLocalWriteFileHook(func(path string, data []byte, mode os.FileMode) error {
			raw, err := RunLocalApply(context.Background(), agentapi.ApplyRequest{
				Ops: []agentapi.FileOp{{
					Type: agentapi.OpWrite, Path: path, Content: string(data),
					Mode: fmt.Sprintf("%04o", mode.Perm()),
				}},
			})
			if err != nil {
				return err
			}
			var result struct {
				OK bool `json:"ok"`
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				return err
			}
			if !result.OK {
				return fmt.Errorf("local apply module rejected write")
			}
			return nil
		})
	})
}
