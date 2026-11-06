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
	invalidateReadCache()
	localFSHookOnce.Do(func() {
		invalidateReadCache()
		nginx.SetLocalMutationHook(func(mutation nginx.LocalMutation) error {
			invalidateReadCache()
			op := agentapi.FileOp{Type: mutation.Type, Path: mutation.Path, Target: mutation.Target, From: mutation.From, To: mutation.To,
				UID: mutation.UID, GID: mutation.GID, Mtime: mutation.Mtime.Unix(), Atime: mutation.Atime.Unix()}
			if mutation.Type == "remove_all" {
				op.Type = "remove_all"
			}
			if mutation.Type == agentapi.OpMkdir || mutation.Type == "chmod" {
				op.Mode = fmt.Sprintf("%04o", mutation.Mode.Perm())
			}

			raw, err := RunLocalApply(context.Background(), agentapi.ApplyRequest{Ops: []agentapi.FileOp{op}})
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
				return fmt.Errorf("local apply module rejected mutation")
			}
			return nil
		})
		nginx.SetLocalWriteFileHook(func(path string, data []byte, mode os.FileMode) error {
			invalidateReadCache()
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
