package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/settings"
	cSettings "github.com/uozi-tech/cosy/settings"
	"github.com/urfave/cli/v3"
)

// AgentCommand runs this binary as a lightweight agent that serves only the
// basic nginx control APIs. Bare `nginx-ui agent` starts the agent, matching
// the `serve` default of the root command.
var AgentCommand = &cli.Command{
	Name:           "agent",
	Usage:          "Run Nginx UI in agent mode serving only basic nginx control APIs",
	DefaultCommand: "serve",
	Commands: []*cli.Command{
		{
			Name:  "serve",
			Usage: "Start the Nginx UI agent",
			Action: func(_ context.Context, _ *cli.Command) error {
				// The root command checks serveRequested after parsing, so this
				// lets `agent serve` fall through into the normal server startup.
				agentmode.Enable()
				serveRequested = true
				return nil
			},
		},
		{
			Name:  "info",
			Usage: "Print the agent identity and connection information",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "secret", Usage: "print the node secret instead of masking it"},
			},
			Action: printAgentInfo,
		},
	},
}

func printAgentInfo(_ context.Context, command *cli.Command) error {
	confPath := command.String("config")
	if _, err := os.Stat(confPath); err != nil {
		return err
	}
	settings.Init(confPath)

	scheme := "http"
	if cSettings.ServerSettings.EnableHTTPS {
		scheme = "https"
	}
	host := strings.TrimSpace(cSettings.ServerSettings.Host)
	if host == "" {
		host = "0.0.0.0"
	}
	listenURL := fmt.Sprintf("%s://%s:%d/", scheme, host, cSettings.ServerSettings.Port)

	secret := settings.RedactedSensitiveValue
	if command.Bool("secret") {
		secret = settings.NodeSettings.Secret
		if secret == "" {
			secret = "(not set)"
		}
	}

	fmt.Printf("Name: %s\n", settings.NodeSettings.Name)
	fmt.Printf("Instance ID: %s\n", settings.NodeSettings.InstanceID)
	fmt.Printf("Listen URL: %s\n", listenURL)
	fmt.Printf("Version: %s\n", version.GetVersionInfo().Version)
	fmt.Printf("Agent protocol: %d\n", agentmode.Protocol)
	fmt.Printf("Secret: %s\n", secret)
	return nil
}
