package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// upgradeWatchdogSubcommand is the hidden entry point of the detached
// rollback watchdog: "<agent> upgrade-watchdog --state <state file>".
const upgradeWatchdogSubcommand = "upgrade-watchdog"

type watchdogOptions struct {
	StatePath string
	BaseURL   string

	PollInterval  time.Duration
	HealthTimeout time.Duration
	StagedWait    time.Duration

	Now   func() time.Time
	Sleep func(time.Duration)

	// Restart stops and starts the agent service. It is injected by tests.
	Restart func(state *upgradeState)

	Audit   *auditLogger
	History *jsonlWriter
	Logger  *log.Logger
}

func (o watchdogOptions) withDefaults() watchdogOptions {
	if o.PollInterval <= 0 {
		o.PollInterval = 2 * time.Second
	}
	if o.HealthTimeout <= 0 {
		o.HealthTimeout = 2 * time.Second
	}
	if o.StagedWait <= 0 {
		o.StagedWait = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Restart == nil {
		o.Restart = func(state *upgradeState) {
			runServiceRestartDetached(state.RestartCmd)
		}
	}
	if o.Logger == nil {
		o.Logger = log.New(io.Discard, "", 0)
	}
	return o
}

// runUpgradeWatchdog is the process entry point of the watchdog subcommand.
// It returns the process exit code.
func runUpgradeWatchdog(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet(upgradeWatchdogSubcommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	statePath := flags.String("state", "", "path to the agent upgrade state file")
	confPath := flags.String("config", "", "path to app.ini (optional)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*statePath) == "" {
		fmt.Fprintln(stderr, "upgrade-watchdog: --state is required")
		return 2
	}

	logger := log.New(stderr, "upgrade-watchdog: ", log.LstdFlags)
	stateDir := filepath.Dir(*statePath)
	options := watchdogOptions{
		StatePath: *statePath,
		Audit:     newAuditLogger(filepath.Join(stateDir, auditFileName)),
		History:   newJSONLWriter(filepath.Join(stateDir, upgradeHistoryFileName)),
		Logger:    logger,
	}
	if baseURL, err := watchdogBaseURL(*confPath, stateDir); err != nil {
		logger.Printf("cannot resolve the agent address, assuming http://127.0.0.1:9000: %v", err)
		options.BaseURL = "http://127.0.0.1:9000"
	} else {
		options.BaseURL = baseURL
	}
	return runWatchdog(options)
}

// watchdogBaseURL derives the loopback health check address from the agent
// configuration. A wildcard listen address is queried on loopback.
func watchdogBaseURL(confPath, stateDir string) (string, error) {
	if strings.TrimSpace(confPath) == "" {
		confPath = filepath.Join(stateDir, "app.ini")
	}
	cfg, err := loadConfig(confPath)
	if err != nil {
		return "", err
	}
	host := strings.TrimSpace(cfg.ServerHost)
	switch host {
	case "", "0.0.0.0", "[::]":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	port := cfg.ServerPort
	if port <= 0 {
		port = 9000
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// runWatchdog implements design §4.5.4: wait for the replacement to land, poll
// /healthz until the target version answers or the deadline expires, then roll
// back to the previous binary and restart the service.
func runWatchdog(rawOptions watchdogOptions) int {
	options := rawOptions.withDefaults()

	state, err := readUpgradeStateFile(options.StatePath)
	if err != nil {
		options.Logger.Printf("cannot read state %s: %v", options.StatePath, err)
		return 1
	}
	if state == nil {
		return 0
	}
	if terminalUpgradePhase(state.Phase) || state.Phase == upgradePhaseBootOK {
		return 0
	}

	// The watchdog is spawned before the rename, so its first read usually sees
	// "staged". Give the replacement a few seconds to land before polling.
	if state.Phase == upgradePhaseStaged {
		stagedDeadline := options.Now().Add(options.StagedWait)
		for options.Now().Before(stagedDeadline) {
			options.Sleep(200 * time.Millisecond)
			next, ok := adoptWatchdogState(options.StatePath, state)
			if !ok {
				return 0
			}
			// boot_ok means the new binary already proved itself while
			// starting; a confirmed/rolled_back state ends the watch.
			if next == nil || next.Phase == upgradePhaseBootOK {
				return 0
			}
			if next.Phase != upgradePhaseStaged {
				state = next
				break
			}
		}
	}

	deadline := state.Deadline
	if deadline.IsZero() {
		deadline = options.Now().Add(defaultUpgradeDeadlineSeconds * time.Second)
	}

	for options.Now().Before(deadline) {
		options.Sleep(options.PollInterval)
		// Re-read every tick: a confirmation removes the state file and a new
		// upgrade replaces it with a different id. Neither is ours to act on.
		latest, ok := adoptWatchdogState(options.StatePath, state)
		if !ok || latest == nil {
			return 0
		}
		if latest.Phase == upgradePhaseBootOK {
			return 0
		}
		state = latest
		if !state.Deadline.IsZero() {
			deadline = state.Deadline
		}
		version, healthErr := fetchHealthVersion(options.BaseURL, options.HealthTimeout)
		if healthErr != nil {
			continue
		}
		if version != state.ToVersion {
			continue
		}
		state.Phase = upgradePhaseBootOK
		_ = writeUpgradeStateFile(options.StatePath, state)
		options.appendHistory(auditWatchdogBootOK, state)
		options.writeAudit(auditWatchdogBootOK, state, "")
		options.Logger.Printf("upgrade %s booted as %s", state.UpgradeID, state.ToVersion)
		return 0
	}

	// Never roll back a state that was replaced by a newer upgrade or already
	// finished while this watchdog was waiting.
	latest, ok := adoptWatchdogState(options.StatePath, state)
	if !ok || latest == nil || latest.Phase == upgradePhaseBootOK {
		return 0
	}
	state = latest
	reason := "the new agent binary did not report the target version before the deadline"
	if err := rollbackFromWatchdog(options, state, reason); err != nil {
		options.writeAudit(auditWatchdogRolledBack, state, reason+": "+err.Error())
		options.Logger.Printf("rollback of upgrade %s failed: %v", state.UpgradeID, err)
		return 1
	}
	options.Logger.Printf("upgrade %s rolled back to %s", state.UpgradeID, state.FromVersion)
	options.Restart(state)
	return 1
}

// adoptWatchdogState refreshes the watched state from disk. It reports false
// when the state is gone, belongs to a different upgrade or reached a terminal
// phase: in every one of those cases this watchdog must stop without acting.
func adoptWatchdogState(statePath string, watched *upgradeState) (*upgradeState, bool) {
	latest, err := readUpgradeStateFile(statePath)
	if err != nil {
		// A transient read error keeps the watchdog waiting; the deadline still
		// bounds the wait.
		return watched, true
	}
	if latest == nil {
		return nil, false
	}
	if latest.UpgradeID != watched.UpgradeID {
		return nil, false
	}
	if terminalUpgradePhase(latest.Phase) {
		return nil, false
	}
	return latest, true
}

func rollbackFromWatchdog(options watchdogOptions, state *upgradeState, reason string) error {
	targetPath := state.TargetPath
	previousPath := state.PreviousPath
	if targetPath == "" || previousPath == "" {
		return errors.New("upgrade state does not record the target and previous paths")
	}
	info, err := os.Stat(previousPath)
	if err != nil || info.IsDir() {
		return errors.New("previous agent binary is unavailable")
	}
	displacedPath := targetPath + upgradeReplacedSuffix
	if err := replaceRunningExecutable(targetPath, previousPath, displacedPath); err != nil {
		return err
	}
	// On Windows displacedPath is the running executable; if it cannot be
	// removed until the service restarts, the next boot cleans it up.
	_ = os.Remove(displacedPath)
	// The backup has been consumed; drop the stale metadata as well.
	_ = os.Remove(targetPath + upgradePreviousMetaSuffix)
	syncDir(filepath.Dir(targetPath))

	state.Phase = upgradePhaseRolledBack
	state.Reason = reason
	_ = writeUpgradeStateFile(options.StatePath, state)
	options.appendHistory(auditWatchdogRolledBack, state)
	options.writeAudit(auditWatchdogRolledBack, state, reason)
	return nil
}

func (o watchdogOptions) appendHistory(event string, state *upgradeState) {
	if o.History == nil {
		return
	}
	entry := struct {
		Time  time.Time     `json:"time"`
		Event string        `json:"event"`
		State *upgradeState `json:"state"`
	}{Time: o.Now(), Event: event, State: state}
	_ = o.History.append(entry)
}

func (o watchdogOptions) writeAudit(event string, state *upgradeState, reason string) {
	if o.Audit == nil {
		return
	}
	entry := auditEvent{Time: o.Now(), Event: event, Reason: reason}
	if state != nil {
		entry.UpgradeID = state.UpgradeID
		entry.FromVersion = state.FromVersion
		entry.ToVersion = state.ToVersion
		entry.SHA256 = state.SHA256
	}
	_ = o.Audit.write(entry)
}

type healthResponse struct {
	Status     string `json:"status"`
	Version    string `json:"version"`
	InstanceID string `json:"instance_id"`
}

func fetchHealthVersion(baseURL string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	response, err := client.Get(strings.TrimRight(baseURL, "/") + "/healthz")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("health check returned %d", response.StatusCode)
	}
	var health healthResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&health); err != nil {
		return "", err
	}
	return health.Version, nil
}
