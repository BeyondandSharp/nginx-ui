// Package nodemodule dispatches a capability action to the module that owns it,
// whether the core hosts the module itself or the request targets another
// node. Callers stop branching on the node kind; the node kind only decides how
// the action reaches the module.
package nodemodule

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// LocalRunner runs modules hosted by this core.
type LocalRunner interface {
	Ensure(ctx context.Context, name string) error
	Run(ctx context.Context, name, action string, params map[string]any) ([]byte, error)
}

var localRunner LocalRunner

// SetLocal installs the runner for modules hosted by this core.
func SetLocal(runner LocalRunner) {
	localRunner = runner
}

// Target resolves the node and client for a request. A local request returns a
// nil node and a nil client, which is the only difference the dispatcher makes
// between the two cases.
func Target(c *gin.Context) (*model.Node, *agentclient.Client, error) {
	if !nodecontext.IsRuntime(c) {
		return nil, nil, nil
	}
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, nil, errors.New("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, nil, err
	}
	return node, client, nil
}

// IsRemote reports whether the request targets another core.
func IsRemote(node *model.Node) bool {
	return node != nil && node.Kind == model.NodeKindRuntime
}

// Ensure installs or activates the module on the selected node.
func Ensure(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error {
	if !IsRemote(node) {
		if localRunner == nil {
			return errors.New("local module host is not available")
		}
		return localRunner.Ensure(ctx, name)
	}
	_, err := agentmodules.EnsureByName(ctx, node, client, name)
	return err
}

// Options tune one module call.
type Options struct {
	// Sensitive actions carry credentials or account material and are audited.
	Sensitive bool
}

// Run executes one action on the module of the selected node.
func Run(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	return RunWith(ctx, node, client, name, action, params, Options{})
}

// RunWith executes one action with explicit options.
func RunWith(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, opts Options) ([]byte, error) {
	if opts.Sensitive {
		moduleaudit.Record(name, action)
	}
	if !IsRemote(node) {
		if localRunner == nil {
			return nil, errors.New("local module host is not available")
		}
		return localRunner.Run(ctx, name, action, params)
	}
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{
		Module: name, Action: action, Params: params, Sensitive: opts.Sensitive,
	})
}

// RunInto ensures the module, runs the action and decodes its JSON response.
func RunInto(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, out any) error {
	return RunIntoWith(ctx, node, client, name, action, params, Options{}, out)
}

// RunIntoWith is RunInto with explicit options.
func RunIntoWith(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any, opts Options, out any) error {
	if err := Ensure(ctx, node, client, name); err != nil {
		return err
	}
	raw, err := RunWith(ctx, node, client, name, action, params, opts)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
